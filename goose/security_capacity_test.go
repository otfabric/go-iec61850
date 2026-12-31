// SPDX-License-Identifier: MIT

package goose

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

func (m *heldReceived) FrameReceived(string) { <-m.release }
func (m *heldReceived) FrameDropped(string)  { m.drops.Add(1) }

// OBS-R03: a Metrics method that does not return for ordinary frames, and
// more of them than its queue holds, neither delay nor drop the calls
// that report an anomaly.
func TestObserver_OrdinaryCallsDoNotHoldAnomalies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &heldReceived{release: make(chan struct{})}
		s, err := NewSubscriber(NewHub().NewPort(MAC{}), SubscriberConfig{Metrics: m, ObservationQueue: 8})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Subscribe(SubscriptionConfig{Handler: func(Event) {}}); err != nil {
			t.Fatal(err)
		}
		for i := range 100 {
			s.HandleFrame(lifecycleFrame(t, uint32(i+1)))
		}
		for range 5 {
			s.HandleFrame(badFrame(t))
		}
		synctest.Wait()
		if got := m.drops.Load(); got != 5 {
			t.Errorf("%d of 5 FrameDropped calls made while FrameReceived is held", got)
		}
		if st := s.ObservationStats(); st.SecurityDropped != 0 || st.Dropped == 0 {
			t.Errorf("SecurityDropped %d, Dropped %d; want 0 and more than 0", st.SecurityDropped, st.Dropped)
		}
		_ = s.Close()
		if got := s.ObservationStats().AbandonedRunning; got != 1 {
			t.Errorf("AbandonedRunning = %d with FrameReceived held after Close, want 1", got)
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
		s, err := NewSubscriber(NewHub().NewPort(MAC{}), SubscriberConfig{Metrics: m, ObservationQueue: 8})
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

// OBS-R03: messages that nobody reads leave room in the event queue for
// the events that report an anomaly, whose own losses are counted.
func TestSubscription_MessagesLeaveRoomForAnomalies(t *testing.T) {
	s, err := NewSubscriber(NewHub().NewPort(MAC{}), SubscriberConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	sub, err := s.Subscribe(SubscriptionConfig{QueueSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	const messages = 20
	for i := range messages {
		s.HandleFrame(lifecycleFrame(t, uint32(i+2)))
	}
	for range anomalyReserve + 5 {
		s.HandleFrame(lifecycleFrame(t, 1)) // out of order
	}
	seen := map[EventKind]int{}
	for len(sub.Events()) > 0 {
		seen[(<-sub.Events()).Kind]++
	}
	sup := sub.Supervision()[0]
	if seen[EventMessage] > 4 || seen[EventOutOfOrder] < anomalyReserve-4 {
		t.Errorf("events queued: %v; want at most 4 messages and the out-of-order events in the reserve", seen)
	}
	if sup.DroppedAnomalies < 5 || sup.DroppedEvents <= sup.DroppedAnomalies {
		t.Errorf("DroppedAnomalies %d, DroppedEvents %d; want at least 5, and more events than anomalies", sup.DroppedAnomalies, sup.DroppedEvents)
	}
}
