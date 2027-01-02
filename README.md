# The Goodnight Minute

One evening reminder, one minute, then a phone-free night. A single Go program serves the pages, sends the reminders and shows the pilot results. It runs on Vercel with a Neon Postgres database, or on any server with a disk using SQLite.

**Reminders are app notifications.** People turn them on at `/remind`; signup asks for a name and a confirmed mobile number once Twilio Verify is set up (`TWILIO_API_KEY`, `TWILIO_API_SECRET`, `TWILIO_VERIFY_SID`), and for neither before that. The number is only for asking testers how it went; the results page lists them. The messages go through Apple's and Google's push services, encrypted, using a key derived from `DATA_KEY`. On an iPhone, the site has to be added to the home screen first (iOS 16.4 or later).

**Texting is built but switched off.** It turns on when the four Twilio settings are present, with its own signup at `/text` (one page, number confirmed by code). Until then `/text` shows the form, switched off, so Twilio's reviewers can read the consent wording. The older, longer form at `/join` still works but nothing links to it. The section "Go live" below is about texting; skip steps 1 and 3 without it.

## Try it

You need Go 1.25 or later and a C compiler (Xcode command line tools on a Mac, `build-essential` on Linux). The compiler is only for SQLite, which dev mode uses.

```
go run . -dev
```

No accounts or keys are needed and no real texts are sent. Open the signup page it prints, turn on reminders in Chrome, then open `/dev/phone`. That page is a pretend phone: press "Skip ahead to the next text" and tap the links. The text signup at `/join` works there too, with any US number. Dev data disappears when you stop the program.

`go test ./...` runs January day by day against a fake clock. Set `TEST_DATABASE_URL` to run it on Postgres too, but only on a scratch database: it drops the tables.

## Go live

1. **Get a texting number approved.** In Twilio, buy a toll-free number and submit toll-free verification, or register a local number for A2P 10DLC. US carriers block texts from unregistered numbers. Reviewers look at the signup page, `https://YOUR-DOMAIN/text`, so put the site online first. Don't set `TWILIO_FROM` until the number is approved, or people will sign up for texts that never arrive. Use these for the form:
   - Use case: one opted-in wellness reminder each evening, optional morning check-in.
   - Opt-in: web form at `/text` with an unchecked consent box, then a code texted to the number and typed back in.
   - Links: `/privacy` and `/terms`.
2. **Host it on Vercel.** See below. The site works before Twilio is set up, with signup closed, so reviewers can read it.
3. **Connect Twilio.** Point the number's incoming message webhook (or the Messaging Service's) at `https://YOUR-DOMAIN/sms/in`, method POST. Delivery reports set themselves up. Leave Twilio's standard STOP handling on, because the app relies on it to send the STOP confirmation.
4. **Record the audio.** `RECORDING.md` has the ten scripts with timings.
5. **Test on your own phone** before inviting anyone. Set `PILOT_START` to today, join, and check: confirmation, evening text, STOP, START, PAUSE, SETTINGS, DELETE, and a link opened after noon the next day.

## Vercel and Neon

`vercel.json` does the setup: it builds the Go server and calls `/cron/tick` every 15 minutes, which is what sends the texts. Set these under Project, Settings, Environment Variables, for Production only, then redeploy:

| Name | Value |
|---|---|
| `DATABASE_URL` | Neon's connection string, from the Connect button in the Neon project |
| `DATA_KEY` | 64 hex characters, from `openssl rand -hex 32`. Keep a copy: without it the stored phone numbers can't be read |
| `CRON_SECRET` | Another `openssl rand -hex 32` |
| `ADMIN_PASSWORD` | At least 12 characters |
| `OPERATOR_NAME`, `SUPPORT_EMAIL` | Shown on the site |
| `TWILIO_ACCOUNT_SID`, `TWILIO_AUTH_TOKEN`, `TWILIO_FROM`, `DISPLAY_NUMBER` | Only for texting, all four together |
| `TWILIO_API_KEY`, `TWILIO_API_SECRET`, `TWILIO_VERIFY_SID` | Together, these make signup confirm a mobile number. They start with `SK`, anything, and `VA` |

Until the first ones are set, the site shows a list of what's missing. Add `PUBLIC_URL` when you attach your own domain.

People pick times on the quarter hour, which is when the schedule runs, so reminders arrive on time on the Pro plan. The free Hobby plan can run it late, doesn't deploy private repositories owned by a GitHub organization, and is for non-commercial use. Running every minute would keep the database awake all day and use up Neon's free allowance.

To host it elsewhere, build `deploy/Dockerfile` from the project root and mount a disk at `/data`. Run one copy if you use SQLite.

Share links with a source, such as `/?src=linkedin`, and `/admin` counts each one separately. Raise `MAX_PARTICIPANTS` to 30, then 50, as rounds open.

## What the rules do

| Situation | What happens |
|---|---|
| Evening text is due | Sent once. If the server is over 30 minutes late, that night is skipped |
| Quiet hours | Nothing scheduled is sent, even if a text is late |
| Two invitations ignored in a row | Three quiet nights, one gentle invitation, then silence until they text RESUME |
| A text fails to arrive | Not counted as ignored, never retried |
| STOP | Ends everything. Joining again on the web doesn't undo it; only START does |
| Morning text | Only with its own consent, only after an evening text that was sent, once |
| Signup without a YES | Deleted after 48 hours |
| After January 31 | No more texts. Signup closes after January 24 |
| March 1 | Phone numbers, time zones, ritual wording and links are erased automatically. The schedule must still be running then |

"Ignored" means no tap and no reply. Opens are counted by a script on the page, so link previews don't count as a person.

Suggestions: the first ritual someone picks becomes their saved preference and leads the page. A ritual rated worse twice running drops to the bottom. "Surprise me" avoids last night's clip and any clip rated worse.

## Privacy

Encrypted phone numbers and consent dates are stored apart from preferences, deliveries and feedback: the `vault` schema in Postgres, or `contacts.db` with SQLite. Activity sits under a random ID. `DATA_KEY` unlocks the numbers, so never store it with the data. Two copies live outside this program: Twilio's message logs, which you should delete or redact when the pilot ends, and Neon's restore history, which keeps deleted rows until its window passes.

## Where things are

- `internal/pilot`: the timing rules, and every script and ritual (`content.go`)
- `internal/app`: sending, replies, pages, results
- `internal/store`: the two databases
- `internal/push`: notifications
- `internal/sms`: Twilio, for texting later
