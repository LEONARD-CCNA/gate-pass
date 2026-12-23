# gate-pass

Event tickets with QR codes, in Go. The organiser adds an event and a list of people; each person gets a ticket page with a code on it; door staff scan the codes with a phone. A ticket gets one person in, once, even if two copies are scanned at two gates in the same instant.

| The ticket | At the door | The second time |
|---|---|---|
| ![A ticket with a QR code, name and number](docs/ticket.png) | ![Green: James Kamau, Student, ticket 10](docs/door-welcome.png) | ![Orange: Already used, with the time and gate](docs/door-already.png) |

## Try it

You need [Go 1.25](https://go.dev/dl/) or newer. SQLite is built in, so there's nothing else to install.

```bash
go build -o gatepass ./cmd/gatepass
./gatepass -demo
```

Open http://127.0.0.1:8070 and sign in with the password `demo`. There's an event with 12 people waiting. Open a ticket in one tab and the door page in another, and paste the ticket's code in.

For a real event:

```bash
GATEPASS_PASSWORD='something long' ./gatepass -data /var/lib/gatepass -listen 127.0.0.1:8070
```

Put it behind a web server with HTTPS (Caddy does this in two lines), because phones only allow the camera on secure pages.

## What it does

**For the organiser**
- Events with a capacity that can't be oversold. A list of people is added whole or not at all.
- Paste names one per line, with a ticket type after a comma, straight from a spreadsheet.
- Download the tickets as CSV with a link for each, ready for a mail merge or WhatsApp. The app itself doesn't send messages.
- Void a ticket that hasn't been used, which frees the place.
- Attendance: arrivals every 15 minutes, by ticket type and by gate, and how many were turned away and why.

**At the door**
- Staff sign in with the event's door code. It opens that event's door page and nothing else.
- Scan with the phone's camera in browsers that can read QR codes (Chrome on Android is one), with a USB or Bluetooth scanner in any browser, or type the code printed under the image.
- One big answer: green with the person's name, orange for a ticket already used (with when and where) or meant for another event, red for anything else.

![The event page, listing tickets and who has arrived](docs/event.png)

![The attendance report](docs/report.png)

## How a ticket is checked

The QR image holds a random 80-bit ticket id and an 80-bit HMAC-SHA256 signature of it, made with a key that stays on the server:

```text
GP1 UK7A EQII ORDB PCYV   JQMU BZH5 W4GP I6C6
    └── ticket id ─────┘   └── signature ────┘
```

1. The signature is worked out again and compared. A made-up code fails here.
2. One SQL statement marks the ticket used **if** it's for this event, not voided and not used yet. The database lets only one of two simultaneous scans make that change, so there's no gap between looking and marking.
3. The result is recorded, whatever it was, for the report.

```text
internal/token   ticket codes and the signing key
internal/store   events, tickets, check-in and reports, in SQLite
internal/web     the pages, sign-in and the door page's script
cmd/gatepass     the command
```

## Security

- The signing key is made on first use in `data/signing.key`, readable only by you. Back it up with the database: without it, tickets already sent out stop working.
- Sessions are signed cookies that end after 14 hours, or as soon as the password changes. Five wrong passwords or door codes from one address mean a five-minute wait. Behind a proxy, everyone shares the proxy's address, so limit sign-in attempts there too.
- Forms sent from other sites are refused, and pages carry a strict Content-Security-Policy.
- Names that look like spreadsheet formulas are made harmless in the CSV.

Anyone with a ticket's link has the ticket, just like a paper one.

## Tests

```bash
go test -race ./...
```

They send 30 copies of one ticket to 30 gates at once and check that exactly one gets in, have 20 people compete for the last 5 places, change every character of a code in turn, and walk through a whole evening in the web pages. CI also issues a ticket, reads its QR image with a separate program (zbar), and checks it in twice.

## Licence

MIT
