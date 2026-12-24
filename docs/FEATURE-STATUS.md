# Support, feature and interop status

What go-iec61850 supports, how each feature is tested and which independent
stacks exchanged it. Status: v1.39.0, interop suite on iec61850-interop v1.8.1
images. Go 1.26 or later (CI: 1.26–1.27).

None of this is a conformance claim: no conformance test has been run, nothing
is certified, and no physical IED has been validated
([KNOWN_LIMITATIONS.md](../KNOWN_LIMITATIONS.md#interoperability)).

Platforms and versioning: [COMPATIBILITY.md](../COMPATIBILITY.md). Scope not
implemented: [KNOWN_LIMITATIONS.md](../KNOWN_LIMITATIONS.md). Per-service and
per-capability detail: [INTEROP.md](../INTEROP.md#iec-61850-edition-service-profile).

## Feature support

✅ supported · ◐ partly (see the notes) · — not implemented · n/a not
applicable.

**Own tests**: go-iec61850 on both sides. *TCP* is real ISO/TCP on loopback
(`make e2e`), *in-memory* is a transport pair or the `l2` hub.

**Independent**: software that is not go-iec61850 exchanged it with
go-iec61850 in the `interop/` suites, on pinned images. "All five" is
libiec61850, iec61850bean, dscsystems, iec61850-rust and cbsigma
(cB-Sigma/iec61850 and iec61850-sim), and results and
exceptions per stack are in the
[per-stack matrix](../COMPATIBILITY.md#per-stack-matrix). "None" means no
independent evidence: the feature must not be described as interoperable.

| Feature | Client | Server | Own tests | Independent |
|---|:---:|:---:|---|---|
| Associate, browse, read, write, dataset read | ✅ | ✅ | TCP, in-memory | all five, both directions |
| Custom TCP dialer (`DialOptions.Dialer`: allowlist, proxy, fault injection) | ✅ | n/a | TCP, in-memory, chaos | n/a |
| Create and delete datasets | ✅ | — | in-memory | none |
| CDC reads: DPS, BCR | ✅ | ✅ | in-memory | all five, both directions |
| URCB reporting | ✅ | ✅ | TCP, in-memory | all five, both directions; iec61850bean has no `Resv`, iec61850-rust refuses TrgOps/IntgPd writes |
| BRCB reporting, EntryID resume, overflow | ✅ | ✅ | in-memory, chaos (overflow across reconnects), go-to-go in `interop/` | none |
| BufTm (buffer time) on the server | n/a | ✅ | in-memory, fake clock (`TestSpec_7_2_17_2_2_9_*`), chaos (concurrent writers) | none |
| Pluggable BRCB buffer (`ReportBuffer`), entry and byte limits | n/a | ✅ in-memory; no persistent implementation | in-memory, fuzz (model FIFO) | n/a |
| Direct and SBO control | ✅ | ✅ | in-memory | all five, both directions |
| SBOw (enhanced security) | ✅ | ✅ | in-memory | libiec61850, dscsystems, iec61850-rust, cbsigma; not iec61850bean |
| CommandTermination | ✅ `OperateWait` | ✅ positive; negative via `OnExecute` | in-memory | positive: libiec61850, dscsystems, iec61850-rust, cbsigma (client); dscsystems's controller waits for ours; negative: none |
| LastApplError on refused controls | ✅ in `ControlError` | ✅ | in-memory | libiec61850, dscsystems, cbsigma (client); iec61850-rust sends none |
| Check conditions: interlocking (hook, CILO EnaOpn/EnaCls) and synchrocheck (hook, RSYN Rel) | ✅ sends Check | ✅ | in-memory, chaos, hostile Oper | none: no pinned adapter sends Check bits |
| Process response of the default operate (DPC travel, OpCnt, position-reached) | n/a | ◐ opt-in model | in-memory | none |
| Quality and timestamps | ✅ | ✅ | in-memory, go-to-go in `interop/` | none as a dedicated scenario |
| Injectable `Clock` with TimeQuality for stamped values (control T and `t`, report TimeStamp/TimeOfEntry, journal, LActTm, GOOSE T, SV refrTm) | ✅ | ✅ | in-memory, fake clock | n/a |
| Several clients at once | ✅ | ✅ | TCP, go-to-go in `interop/` | none |
| Setting groups (value bank per group, SCL `sGroup`) | ✅ | ✅ in memory | in-memory, TCP, chaos, fuzz (SGCB decode, writes) | none: no adapter in the pinned images covers SGCB |
| Journals | ✅ | ◐ in-memory | in-memory | none here; go-mms's interop covers the MMS journal services |
| Files | ✅ | ◐ needs a `FileProvider` | in-memory | none here; go-mms's interop covers the MMS file services |
| GOOSE publisher and subscriber | ✅ subscriber | ✅ publisher | in-memory hub, chaos, raw socket | libiec61850, dscsystems, iec61850-rust, cbsigma, both directions |
| Server GoCB published on data change | n/a | ✅ | in-memory hub | libiec61850, dscsystems, iec61850-rust, cbsigma |
| GoCB read and write over MMS | ✅ | ✅ | in-memory | none |
| SV publisher and subscriber (9-2LE, generic) | ✅ subscriber | ✅ publisher | in-memory hub, chaos | libiec61850, dscsystems, iec61850-rust, both directions; libiec61850's subscriber skips the generic stream |
| Server MSVCB published at `smpRate` | n/a | ✅ | in-memory hub | libiec61850, dscsystems, iec61850-rust |
| MSVCB read over MMS | ✅ | ✅ | in-memory | libiec61850, dscsystems |
| MSVCB write over MMS | ✅ | ✅ | in-memory | none |
| R-GOOSE and R-SV over UDP (`rsession`, HMAC-SHA256) | ✅ subscriber | ✅ publisher | UDP loopback (IPv4, IPv6), multicast, hand-built SPDU vectors, tamper and replay, fuzz; sender `address:port` reported (`RecvFrom`, `Frame.From`) | dscsystems, both directions (iec61850-interop v1.8.1): versions 1 and 2, HMAC-SHA256-80/-128/-256, refusal of forged, unsecured and replayed SPDUs. libiec61850, both directions: Go → libiec61850 versions 1 and 2 with HMAC-SHA256-128/-256 and `Config.InclusiveAPDULength`, libiec61850 → Go version 2 with HMAC-SHA256-128/-256; its other profiles are asserted expected failures (COMPATIBILITY.md⁹) |
| Layer-2 GOOSE/SV authentication (IEC 62351-6) | ⬜ open, to do | ⬜ open, to do | n/a | n/a — blocked on the IEC 62351-6 specification |
| SCL parse, validate, flatten, generate | n/a | model from SCL | fixtures, specification examples, ABB CID files | peers load the same ICD fixture; no independent validator compares results |
| TLS | ◐ through go-mms | ◐ through go-mms | none here | none; see [SECURITY.md](../SECURITY.md) |

The go-to-go tests in `interop/` have the build tag but no adapter, so they
are not independent evidence, although they sit in that directory
([TESTING.md](../TESTING.md#interop)).
