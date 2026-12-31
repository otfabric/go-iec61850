// SPDX-License-Identifier: MIT

package sv

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
)

type heldReceived struct {
	NopMetrics
	release chan struct{}
	drops   atomic.Int64
}

func (m *heldReceived) ASDUReceived(string) { <-m.release }
func (m *heldReceived) FrameDropped(string) { m.drops.Add(1) }

// OBS-R03: a Metrics method that does not return for ordinary frames, and
// more of them than its queue holds, neither delay nor drop the calls
// that report an anomaly.
func TestObserver_OrdinaryCallsDoNotHoldAnomalies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &heldReceived{release: make(chan struct{})}
		s, err := NewSubscriber(nil, SubscriberConfig{Metrics: m, ObservationQueue: 8})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Subscribe(SubscriptionConfig{}); err != nil {
			t.Fatal(err)
		}
		for i := range 100 {
			raw, err := Encode(&Frame{Dst: testDst, Src: testSrc, AppID: 0x4000, PDU: PDU{ASDUs: []ASDU{
				{SvID: "MU01", SmpCnt: uint16(i), ConfRev: 1, SmpSynch: 1, Sample: leSample(int32(i))},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			s.HandleFrame(raw)
		}
		for range 5 {
			s.HandleFrame(badFrame(t))
		}
		synctest.Wait()
		if got := m.drops.Load(); got != 5 {
			t.Errorf("%d of 5 FrameDropped calls made while ASDUReceived is held", got)
		}
		if st := s.ObservationStats(); st.SecurityDropped != 0 || st.Dropped == 0 {
			t.Errorf("SecurityDropped %d, Dropped %d; want 0 and more than 0", st.SecurityDropped, st.Dropped)
		}
		_ = s.Close()
		if got := s.ObservationStats().AbandonedRunning; got != 1 {
			t.Errorf("AbandonedRunning = %d with ASDUReceived held after Close, want 1", got)
		}
		close(m.release)
		synctest.Wait()
		if got := s.ObservationStats().AbandonedRunning; got != 0 {
			t.Errorf("AbandonedRunning = %d after the return, want 0", got)
		}
	})
}

type heldDropped struct {
	NopMetrics
	release chan struct{}
}

func (m heldDropped) FrameDropped(string) { <-m.release }

// OBS-R03: a flood of anomalies with a method that does not return is
// bounded by its queue and counted in SecurityDropped.
func TestObserver_AnomalyFloodBoundedAndCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := heldDropped{release: make(chan struct{})}
		s, err := NewSubscriber(nil, SubscriberConfig{Metrics: m, ObservationQueue: 8})
		if err != nil {
			t.Fatal(err)
		}
		s.HandleFrame(badFrame(t))
		synctest.Wait()
		for range 20 {
			s.HandleFrame(badFrame(t))
		}
		if st := s.ObservationStats(); st.SecurityDropped != 12 || st.Dropped != 12 {
			t.Errorf("SecurityDropped %d, Dropped %d; want 12 and 12", st.SecurityDropped, st.Dropped)
		}
		close(m.release)
		synctest.Wait()
		_ = s.Close()
	})
}
