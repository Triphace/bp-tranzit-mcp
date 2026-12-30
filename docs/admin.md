# Admin pages

`/admin` in the image starts the admin pages, a web service of their own. They show the person who runs the server what the server did:

- **Overview:** how much of the day's limit for requests to BKK is used, today's calls, and the last 14 days.
- **Limits:** for today or another day, how many calls each assistant made and how much of its daily limit that is, how many requests to BKK it caused, and how often a limit refused it. Below that, the same day by day.
- **Traffic:** which tools are called and which clients call, over 7, 14 or 30 days, how many people called from ChatGPT each day, why calls got no answer, and why answers had no result.
- **Events:** the warnings and errors of the last 30 days.
- **Control:** a notice for the people who use the server, a pause, a lower daily limit and blocked networks. See [Control](#control).

All but the last read the log that the server writes on Cloud Run, and nothing else. The pages don't know the BKK key, and show nothing about what was asked, because the server doesn't log that. A network address appears only if it went over its daily limit. The server runs the same without the pages.

## Control

The control page stores the operator's settings as one document, `settings`, in the Firestore collection of the server's counts by day. The server reads it when a call comes and its copy is older than 30 seconds, so a change is in force with the next call, half a minute later at most. Without `FIRESTORE_COLLECTION` the page is off, and the pages only read.

| Setting | What the server does |
| --- | --- |
| Runs with a notice | Every answer holds the message in the field `service_notice`, and an answer that failed holds it after the error. Assistants are told to pass it on. |
| Paused | Every call gets the message instead of an answer, and nothing is sent to BKK. Without a message it says that the server is paused. `PAUSED=true` does the same from a deploy, and the page can't undo that one. |
| Daily limit | Lowers `DAILY_REQUEST_LIMIT` for as long as it is set. A number above the server's own limit changes nothing: raising it takes a deploy. |
| Blocked networks | They get no answer, like those in `BLOCKED_NETWORKS`. At most 100. |

The message is one line of at most 300 characters. The assistant gets it and tells the person in its own words, so it isn't always shown as written. The trip card doesn't show it.

If the server can't read the settings, it goes on with the last ones that it read, and its log says `the settings can't be read`. A server that has just started and can't read them runs without any: it answers even if the page says paused. `PAUSED=true` is the pause that doesn't depend on Firestore.

Whoever gets into the pages can put a text before every assistant that calls the server. That is why only one account may enter, and why the message is short, one line, and handed over as a quoted message from the operator. A change is only taken from a form of the page itself: it needs the session, the page's own address as `Origin`, and a mark that only a page of that session holds. Each change is in the log of the pages (`settings saved`) with the message.

## Who can open them

The person signs in with their Claude account, through [Sign in with Claude](https://platform.claude.com/docs/en/manage-claude/oauth-apps/sign-in-with-claude). Claude tells the pages only an identifier of the account: no name, no email address.

Exactly one account may enter: the one whose identifier is in `ADMIN_SUBJECT`. Two things stand in the way of everyone else:

1. The OAuth app stays in testing in the Claude Console, where only its test users can sign in at all.
2. The pages compare the identifier that Claude returns with `ADMIN_SUBJECT`, and start a session only for that one.

Nothing stands before the pages but their own checks: the service is open to the internet, as Sign in with Claude needs it to be. Every page except the sign-in asks for the session. A session lasts 12 hours and is a signed cookie that scripts and other websites can't read. The pages hold no scripts at all.

A stranger can't keep you out by trying to sign in again and again: each network address has its own limit, 10 tries and then one every 6 seconds. The address is the last entry of `X-Forwarded-For`, which Cloud Run adds. Behind another proxy or a load balancer that entry can be the same for everyone, so change this before you put one in front. Someone with thousands of addresses can still get in the way of a sign-in, but not of a session that has started.

Sign in with Claude is a beta service. If it changes or fails, the pages can't be opened until they are updated. The server isn't affected, and Google Cloud's own console still shows the log.

## Settings

| Variable | Default | Meaning |
| --- | --- | --- |
| `ADMIN_URL` | required | Where browsers reach the pages, such as `https://admin.example.com`: `https`, a host, no path. Requests for another host are sent there. |
| `CLAUDE_CLIENT_ID` | required | Client ID of the OAuth app in the Claude Console. |
| `CLAUDE_CLIENT_SECRET` | required | Client secret of the OAuth app. Keep it in a secret store. It also signs the sessions, so a new secret ends them. |
| `ADMIN_SUBJECT` | none | Identifier of the one Claude account that may enter. While it is empty, nobody may. |
| `LOG_SERVICE` | `bp-tranzit-mcp` | Name of the Cloud Run service whose log is shown. |
| `LOG_VIEW` | none | A log view of the project's `_Default` bucket to read through. Without it the whole project's log is read, which needs a wider permission. |
| `FIRESTORE_COLLECTION` | none | The server's `FIRESTORE_COLLECTION`. The control page keeps the operator's settings there. While it is empty, that page is off. |
| `PORT` | `8080` | Port of the HTTP server. |

## Set it up on Google Cloud

The pages run as a second Cloud Run service from the same image as the server, with their own account.

1. **Log view.** The platform's log of requests holds network addresses and the path of the server. A view keeps the pages away from it:

   ```sh
   gcloud logging views create transit-admin --bucket=_Default --location=global \
     --log-filter='log_id("run.googleapis.com/stderr") AND resource.type="cloud_run_revision"'
   ```

2. **Account.** Create a service account for the pages, and let it read through that view only:

   ```sh
   gcloud iam service-accounts create transit-admin-run
   gcloud logging views add-iam-policy-binding transit-admin --bucket=_Default --location=global \
     --member=serviceAccount:transit-admin-run@PROJECT.iam.gserviceaccount.com --role=roles/logging.viewAccessor
   ```

3. **OAuth app.** In the [Claude Console](https://platform.claude.com/customers/oauth-apps), create an app that can *Sign in with Claude for individuals*, as a confidential client, with the redirect URI `ADMIN_URL` + `/login/callback`. Leave it in testing, with yourself as its only test user. Create a client secret, put it into Secret Manager, and let the account of the pages read that one secret.

4. **Service.** Deploy the image of a release with `/admin` as its command, the account from step 2, at most one instance, and the settings above. It must allow unauthenticated requests: the pages have their own sign-in.

5. **First sign-in.** Open the pages and sign in. You are refused, and the log of the pages holds a line `sign-in refused: not the account that may enter` with a `subject`. Set `ADMIN_SUBJECT` to it, and sign in again.

6. **Control.** The server must already keep its count in Firestore. Let the account of the pages write there, and tell the pages the collection:

   ```sh
   gcloud projects add-iam-policy-binding PROJECT \
     --member=serviceAccount:transit-admin-run@PROJECT.iam.gserviceaccount.com --role=roles/datastore.user
   gcloud run services update bp-tranzit-admin --update-env-vars=FIRESTORE_COLLECTION=transit-quota
   ```

   The role covers the whole database, so the account could also change the counts by day. The pages only read and write the one document. Then try it: pause the server on the control page, call a tool within a minute (it must answer with your message), and let it run again.

Then try what must not work: open a page in a private window (it must lead to the sign-in), and sign in with another Claude account (Claude must refuse it while the app is in testing).

## Limits

- The numbers come from the log, so they go back as far as Cloud Logging keeps it: 30 days by default.
- The log is read at most once a minute, and at most 6,000 calls for each 5 days. With more, or if Cloud Logging takes longer than 40 seconds, the pages show what was read and say that earlier days can be incomplete. The control page doesn't wait for that.
- The calls of an assistant are in the log at once. Its requests to BKK and its refusals come as sums, about 10 to 15 minutes later, and only from servers that write `use of the day`. For days before that, the limits page has only the calls.
- The server counts the calls of an assistant in memory, so it begins again after a restart. The limits page adds up the whole day, and can show more than the server has counted. It compares earlier days with today's limits.
- ChatGPT has no limit for all of its users together: each has their own.
- The overview shows the state and the limit that are stored, not what the server has read. The two differ for half a minute after a change, and for as long as the server can't read the settings.
- The number of people is for ChatGPT only, because the other assistants don't tell their users apart. The server writes it when the day is over or when it stops, and begins again after a restart. A day with several numbers is shown as a range: at least the largest, at most the sum. Today's number is missing or too low until the day is over.
- Requests to BKK by day are the highest count that a call of that day logged. Calls that the limits for a network address refused aren't in the log one by one, so only the events tell them, as a count for each day.
