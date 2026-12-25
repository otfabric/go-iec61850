# IEC 61850 protocol introduction

For readers who do not know IEC 61850 yet. It explains the words and the
shape of the standard that the other documents of `go-iec61850` assume. It
does not replace the IEC 61850 series.

## What it is

IEC 61850 is the standard for communication inside electrical substations,
and increasingly for wind farms, hydro plants and distributed generation. The
IEC publishes it in many parts.

It differs from older protocols in one point. Modbus or IEC 104 give you
"register 40012" or "point 4001", and a separate list says what that is. IEC
61850 standardises the **meaning**: every device calls the position of a
circuit breaker `XCBR.Pos` and the total active power `MMXU.TotW`. It also
defines a file format that describes a whole substation.

`go-iec61850` implements the client and server side and the fast messages
below; [KNOWN_LIMITATIONS.md](KNOWN_LIMITATIONS.md) lists what it does not do.

## Roles and data model

A device is an **IED**, an intelligent electronic device: a protection relay,
a bay controller, a merging unit. It is a server; the station computer or the
gateway is its client. Between themselves, IEDs publish and subscribe.

Data are a tree, and a name is the path through it:

```text
Relay1LD0 / MMXU1 . TotW . mag . f
    │         │       │      └──┴─ data attributes: magnitude, as a float
    │         │       └─ data object: total active power
    │         └─ logical node: measurement, instance 1
    └─ logical device: a group of functions in the IED
```

Each attribute also has a **functional constraint**, two letters for its
purpose: `ST` is status, `MX` a measured value, `CO` control, `CF`
configuration, `SP` a setting.

Three protocols carry the data, by how fast they have to be:

| Protocol | Pattern | Used for |
|---|---|---|
| **MMS** | client and server | reading, reports, control, files, settings |
| **GOOSE** | publish and subscribe, within milliseconds | trips, interlocking |
| **Sampled Values** | a continuous stream, thousands per second | digitised current and voltage |

## On the wire

```text
MMS                               GOOSE             Sampled Values
TCP port 102                      Ethernet          Ethernet
  └─ TPKT, COTP                   type 0x88B8       type 0x88BA
       └─ ISO session, presentation
            └─ MMS
```

| Layer | Role | Package |
|---|---|---|
| MMS | the client and server protocol | [go-mms](https://github.com/otfabric/go-mms) |
| Model and services | names, reports, control on top of MMS | `iec61850` (module root) |
| GOOSE, Sampled Values | frames, publishers, subscribers | `goose`, `sv`, over `l2` |
| Over IP | GOOSE and Sampled Values in UDP, with signatures | `rsession` |
| Configuration files | SCL parsing and validation | `scl` |

GOOSE and Sampled Values go directly into Ethernet frames, so they do not
cross a router, and they usually need raw network access on the host.

## A typical exchange

```mermaid
sequenceDiagram
    participant C as Client
    participant S as IED
    C->>S: connect, port 102
    C->>S: which logical devices and nodes do you have?
    S-->>C: names
    C->>S: reserve and enable report control block
    S-->>C: accepted
    S-->>C: report: Pos changed, with quality and time
    C->>S: select, then operate Pos
    S-->>C: accepted
    S-->>C: command termination
```

- A client does not have to poll: it enables a **report control block**, and
  the server sends the members of a **data set** when they change.
- GOOSE has no answer. The publisher repeats the message, quickly after a
  change and then slower, and a subscriber that hears nothing for the stated
  time knows that the publisher is gone.

## Terms

| Term | Meaning |
|---|---|
| IED | a device that speaks IEC 61850 |
| LD, LN | logical device, logical node; `XCBR` breaker, `MMXU` measurement, `PTOC` time overcurrent protection |
| DO, DA | data object and data attribute |
| CDC | common data class: the standard structure of a data object |
| FC | functional constraint |
| Data set | a named list of attributes that are sent together |
| RCB | report control block; **buffered** keeps reports while the client is away, **unbuffered** does not |
| SBO | select before operate: a command in two steps |
| SCL | the XML language of the configuration files: ICD for a device type, SCD for a substation, CID for one configured IED |
| Merging unit | the device that digitises current and voltage and sends Sampled Values |
| ACSI, SCSM | the abstract services, and their mapping to a protocol such as MMS |

## Security

The base standard has almost none: MMS allows a password in clear text, and a
GOOSE message is accepted from whoever can send an Ethernet frame. IEC 62351
adds TLS for MMS and signatures for GOOSE and Sampled Values, and the routed
versions carry signatures of their own. Most substations rely on a separate
network. [SECURITY.md](SECURITY.md) has the settings of this library.

## What to read next

- [README.md](README.md): install and quick start
- [GOOSE.md](GOOSE.md) and [SV.md](SV.md): the fast messages
- [KNOWN_LIMITATIONS.md](KNOWN_LIMITATIONS.md): what is not implemented
- [go-mms's introduction](https://github.com/otfabric/go-mms/blob/main/PROTOCOL.md): the layer below
- the IEC 61850 series, sold by the [IEC](https://webstore.iec.ch/); start with
  part 7-1, which explains the principles
