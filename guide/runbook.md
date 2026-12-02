# Operations runbook

## Before you start

- Go (to build). A ThousandEyes API token with read access to the account group. A Forward login
  with rights to read the network and to create checks.
- Secrets come from the environment only:

| Variable | Meaning |
| :--- | :--- |
| `TE_API_TOKEN` | ThousandEyes API token, sent only to `api.thousandeyes.com` |
| `FWD_URL` | Forward base URL (https) |
| `FWD_USER`, `FWD_PASS` | Forward credentials, sent only to that host's `/api` |

Keep them in a file with mode 600 outside the repository, and load it with
`set -a; . FILE; set +a`.

    go build -o forward-1keyes ./src/cmd/forward-1keyes

## Routine run

1. **Plan.** Reads only.

       forward-1keyes plan --network "<Forward network>" --te-account-group "<account group>"

   Useful flags: `--test-id`, `--include-name`, `--exclude-name`, `--include-label`,
   `--exclude-label`, `--ignore-agent-subnet CIDR`, `--max-flows` (default 500), `--resolver ip:port`,
   `--json`.
   `forward-1keyes plan --help` lists them all.

2. **Review the table.** For every row check the outcome, and the source prefix in the name.

   | Outcome | Meaning |
   | :--- | :--- |
   | create | a new check |
   | update | an existing managed check whose content changed |
   | unchanged | nothing to do |
   | stale | a managed check with no test behind it any more; it is left in place. **Read its detail**: while an [agent is not online](#an-agent-that-is-not-online) it may only look stale |
   | collision | something stands in the way: the name is already taken, two managed checks share a key, or a managed check's tags are malformed or from a newer version |
   | not_importable | the test cannot be made into a check; the row says why |

3. **Approve and apply** with the digest the plan printed:

       forward-1keyes apply --plan forward-1keyes.plan.json --digest sha256:<hex>

   `apply` reads both systems again and refuses if the plan file, the digest or the world
   changed since the plan. If it refuses, plan again and review again.

4. **Verify.**

       forward-1keyes status --network "<Forward network>"

   Then run `plan` once more: applied checks read `unchanged`.

5. **Read the results** in Forward under Verify, Intent. Managed checks are named
   `1keyes: <test name> [<test id>] <source> #<key>`.

## Compare what was measured with what is modelled

    forward-1keyes report --network "<Forward network>" --te-account-group "<account group>"

`report` only reads. It takes the same selection, `--resolver` and `--ignore-agent-subnet` flags as
`plan`, plus `--window` (how far back to read measurements, default `1h`), `--json` and
`--out FILE`.

![report from the lab](images/cli-report.png)

For each check it takes the latest network result per test, agent and destination. A result with
an error, or 100% loss, is failing; 0% loss is working; anything between is degraded. A result with
neither is unknown, never working.

| Verdict | Look first at |
| :--- | :--- |
| healthy | nothing to do |
| both-blocked | the path in Forward |
| network-allows | the destination service, the circuit, live device state, or an old snapshot |
| model-disagrees | the check's source address, then collect the network again |
| inconclusive | the records: no data, disagreeing agents, **any** partial loss, no pass or fail in Forward, or an outdated result |

- **Any loss at all makes a check inconclusive**, even 2%. In the lab, one five-minute round showed
  2% and 6% loss while the machine running it was busy, and the next round was clean.
- Each row shows when it was measured and when the snapshot was processed, and says when a
  measurement is older than the snapshot.
- ThousandEyes results do not say which source address an agent used. An agent with several
  modelled addresses has one check per address, all judged against the same measurement. Use
  `--ignore-agent-subnet`.
- Agent-to-agent checks are listed but not compared yet. Stale checks and tests without a check are
  listed with the reason.
- While an [agent of a selected test is not online](#an-agent-that-is-not-online), the exit status is
  2 even if every compared check is healthy.

Exit status: **0** only when something was compared and every compared check is healthy; **2** for
any other result, including nothing to compare; **1** on an error. A result that cannot be read or
decoded is an error, never "no data".

## What changed since the last snapshot, and a notification

    forward-1keyes changes --network "<Forward network>" --te-account-group "<account group>"

`changes` only reads ThousandEyes and Forward. It compares your managed checks on the latest
processed snapshot with the one before it, or with `--since <snapshot ID>`. Predictions and drafts
are never compared. It takes the same selection, `--resolver` and `--ignore-agent-subnet` flags as
`plan`, plus `--json`.

![a blocked port, then its repair](images/cli-changes.png)

| Change | Meaning |
| :--- | :--- |
| broke | PASS became FAIL |
| recovered | FAIL became PASS |
| added | only on the newer snapshot; its status is shown |
| removed | only on the older snapshot. Deleting a check in Forward removes it from that snapshot on; older ones keep it |
| changed | any other change of status |
| unknown | a result is outdated on either side, so it is never called broke or recovered |

Each change names the ThousandEyes tests behind the check, and the last line counts what `plan` would
do now.

### Notifications

    NOTIFY_URL=https://... forward-1keyes changes ... --notify

With `--notify`, one JSON message is posted when there is a change, or a create, update, stale or
collision row. It has a `text` summary (so a chat incoming webhook can show it), `from`, `to`,
`changes` and `plan`.

- `NOTIFY_URL` comes from the environment only, must be https, and is treated as a secret: it is never
  printed or logged, and a redirect is not followed. The notification carries no ThousandEyes or
  Forward credential.
- With `NOTIFY_SECRET` set, the header `X-1keyes-Signature: sha256=<hex>` is the HMAC-SHA256 of the
  exact body. A receiver should compute it and compare before trusting a message.
- A delivery that is not answered with 2xx makes the run exit 1. There is no retry.
- Check names, test IDs and statuses go to whatever address you set. Choose it accordingly.

### Running it

It runs no server: run it from a timer, or from whatever handles a Forward webhook for a processed
snapshot. Give it a file to remember where it got to:

    forward-1keyes changes ... --state /var/lib/forward-1keyes/state.json --notify

- The first run compares the latest processed snapshot with the one before it and writes the file. Each
  later run compares from the remembered snapshot to the latest, so nothing is repeated and nothing is
  missed when several snapshots arrived between runs.
- If the latest processed snapshot is the remembered one, it says `nothing new`, sends nothing and exits
  0. It still reads Forward, so an unreachable Forward is an error (exit 1), never "nothing new".
- The file is written only when the run finished: the comparison was made and, with `--notify`, the
  message was answered with 2xx (or there was nothing to send). Exit 2 counts as finished. A run that
  fails leaves the file as it was, so the next run covers the same pair again; a receiver may then see
  the same message twice. With `--json`, `state_written` says whether the file was written.
- The file holds the network ID, the account group ID, the snapshot ID, the time and the tool version,
  and no secret. It is written whole or not at all, mode 600. A file for another network or account
  group, one that is not valid, has an unknown field, is over 64 KiB or is not a regular file is refused.
  A remembered snapshot that is no longer processed is an error: delete the file to start over.
- `--state` cannot be combined with `--since`. If the file is lost, the next run compares the latest
  snapshot with the one before it.
- The tool takes no lock; do not run two at once on one file. The shipped units do not overlap runs; the
  cron example keeps its lock in the state directory (`.lock`: leave it there).
- A state file the run could not write is refused before anything is read or sent, so a read-only
  or missing directory does not cause the same message every run.
- The environment file is read by systemd and, in the cron example, by `sh`: quote a value that holds a
  space, `$`, `&` or a backtick for `sh`, and use systemd's own quoting for the unit.

The `deploy/` directory has a systemd service and timer and a cron line that run exactly this, read the
secrets from an owner-only environment file (mode 600) and keep the file in a directory the service owns.
They hold no secret.

A change that breaks and recovers between two runs does not show. A standing stale check is reported on
every run until you delete it.

Exit status: **0** when two snapshots were compared and there is nothing to tell, or nothing is new;
**2** when there is a change or waiting work, or only one snapshot; **1** on an error. A failed read is
an error, never "no change", and nothing is sent.

## Record ThousandEyes data and replay it

Use this when a demo has to work without ThousandEyes: the trial has ended, the lab agent is off, or
there is no route to `api.thousandeyes.com`.

    forward-1keyes record --te-account-group "<account group>" --out thousandeyes.rec.json

![record](images/cli-record.png)

`record` reads ThousandEyes and resolves the test targets' names. It does not contact Forward and
needs no Forward variable. It saves what the tool decoded (never the API's responses, a token or a
header), and a test URL loses its user, query and fragment. The file is mode 600 and is written only
after every read succeeded, so a failed run leaves no file and an existing file untouched. Replacing
one needs `--force`. On a filesystem that cannot make a hard link (some network mounts) use `--force`
as well. Treat the file like the plan file: it holds test names, targets and internal addresses.

Then add `--te-replay <file>` to `plan`, `apply`, `report`, `changes` or `listen` (for `listen`, see
[demonstrating an alert](webhooks.md#demonstrating-an-alert-from-a-recording)):

    forward-1keyes report --network "<Forward network>" --te-account-group "<account group>" \
      --te-replay thousandeyes.rec.json

![report from a recording](images/cli-replay-report.png)

- **No ThousandEyes, no DNS.** `TE_API_TOKEN` is not read, no ThousandEyes client is built and nothing
  is resolved; `--resolver` with `--te-replay` is refused. Forward is still read, and written by
  `apply`, exactly as without it, so it must be reachable and hold a network that matches the
  recorded addresses.
- **Time is the recording's.** `--window` counts back from when the recording was made, never from
  now, and a window longer than the recorded one is refused. Measurement times are shown as recorded.
  Beside a newer snapshot a replay can show a disagreement that no longer means anything.
- **It never looks live.** A line near the top of the plan, report and changes output, their JSON, the report file and the notification all say the data is a recording, with the
  time and the file's SHA-256. This cannot be turned off.
- **A plan remembers its source.** A plan made from a recording stores the file's SHA-256 and recording
  time inside what its digest covers.

![plan from a recording](images/cli-replay-plan.png)

  `apply` then refuses the plan unless `--te-replay` names a file with that SHA-256, and refuses
  `--te-replay` for a plan made from live data. A plan made from live data is unchanged.
- **The file is untrusted input.** It is refused when it is over 64 MiB, has an unknown format,
  version or field, has data after the JSON, holds a value the live reader would reject, or was made
  for another account group.

## Removing or backing out

The tool never deletes or deactivates a check, and its HTTP client refuses DELETE. To remove
checks, delete them in the Forward UI. They are identified by the tag
`managed-by:com.forward.1keyes`. Before deleting a `stale` check, run `plan` and read the row's detail:
if it [may only look stale](#an-agent-that-is-not-online), keep it.

## Troubleshooting

| What you see | Likely cause and action |
| :--- | :--- |
| `not_importable`: the destination is outside the modelled network | No collected interface has a subnet holding the address. Collect the device that connects it. |
| `not_importable`: the network's internet node has no connection to the model | The test runs from a ThousandEyes cloud agent. See below. |
| `not_importable`: the agent is not in the modelled network | The agent's address is in no collected subnet. |
| `not_importable`: a test is disabled | Enable it in ThousandEyes if you want it checked. |
| ThousandEyes refuses a test to a private address: "Can only use private BGP Monitors for a local address" | Create the test with BGP measurements off. |
| `apply` refuses with a digest or drift message | Something changed after the plan. Plan again. |
| A check FAILs while ThousandEyes shows the path working | Check the source prefix in the name first, then whether the model is current (collect again). |

Add `--debug` to log each request's method, path, status and duration. `--debug-bodies` adds
bodies with secrets removed, cut at 4096 bytes; a body over 1 MiB is not logged, only its size.

### An agent that is not online

When ThousandEyes reports an enterprise agent as `offline` or `disabled` (for a cluster, the cluster or
any member it lists), the tool does not use its addresses: what the agent last reported may be old or
incomplete. A state the tool does not know is treated the same way and shown as `unknown`. An agent
with no state given, and a cloud agent, are treated as online.

`plan` and `report` print a line for each such agent that an enabled test names, whether or not the
test is selected, and `changes` prints one line naming them all. Their JSON, the `changes` notification and the plan file carry the same list
as `agents_not_online`.

| What you see | What it means |
| :--- | :--- |
| a test is not importable, naming the agent | nothing is planned or compared for what needs that agent's location. Other agents of the same test are still planned and compared, except in an agent-to-agent test, which is left out whole |
| a `stale` row "may only look stale" | the check may be perfectly good. **Do not delete it** until the agent is back and the row is still stale. Which rows the agent affects is not worked out, so every stale row says this |
| a `create` row "may already exist under another key" | leaving flows out can change which key a shared check gets |
| `plan` is not appliable, exit 3 | an agent of a selected test is not online and something would be created or updated. Nothing is written on a partial view |

To write again: bring the agent back, take it off its tests in ThousandEyes, or leave those tests out
with the selection flags (their checks then show as stale, with the warning). There is no flag to
override it. While an agent of a selected test is not online, `report` exits 2, an alert answer for a
test that needs it says why it was not compared, and no `--ignore-agent-subnet` is suggested.

A `changes` run sends nothing for an agent going offline if no check changed and no work is waiting.
A recording keeps the state, and a replay behaves the same way; an older version of the tool refuses a
recording that holds one. An agent can drop after ThousandEyes last reported it online: that report is
still used. `--debug-bodies` logs ThousandEyes replies as they arrive, these two fields included.

### A check from an address the test does not use

ThousandEyes reports every address of an agent. If more than one of them is in the Forward model,
for example a management address on a collected management network, each one gives a check. Look
at the source prefix in the plan table before applying, and leave the unwanted subnet out:

    forward-1keyes plan ... --ignore-agent-subnet 172.28.28.0/24

The flag is repeatable. It removes **agent** addresses inside the prefix before the agent is
located, wherever an agent is used: as a source, as an agent-to-agent target, or as the
destination of a return test. It never filters a test's destination host. An agent left with no
address is reported as not importable. The plan file records the prefixes, so the digest you
approve covers them.

Use the same flag on every later plan. Checks already applied from an ignored subnet are shown as
`stale` and left in Forward; delete them in the Forward UI if you want them gone, unless the row
says it [may only look stale](#an-agent-that-is-not-online):

![the same lab with the management subnet ignored](images/cli-ignore-subnet.png)

### The warning about more than one source

`plan` writes a warning to standard error when, after `--ignore-agent-subnet`, one agent gives one
test two or more source prefixes on the way to the target. For each such agent it reads the test's
ThousandEyes path visualization results of the last hour and lists every prefix as `seen`, with
the addresses seen, or `not seen` (`not seen in the results read` when a test could not be read, was
not read, or reported nothing for the agent). Only `plan` does this. The warning is not part of the plan:
the plan file, its digest, the `--json` output and the exit status are the same with or without
it, and `apply` does not check it.

It suggests `--ignore-agent-subnet` for a prefix that was not seen, and only when all of these
hold. It never adds the flag itself.

- Every test the agent is warned about was read in full, and each reported a source address for
  that agent.
- At least one of the agent's prefixes was seen.
- The agent is not an enterprise cluster.
- No other agent with a planned flow, as a source or a destination, has an address in the prefix.
  If one does, the warning names it.
- No planned check goes to the warned agent in the prefix, as the return check of a two-way or
  from-target agent-to-agent test does. That traffic is not looked up, so the warning says no flag
  is suggested and why. The flag would remove the agent's address there too; you can still add it
  yourself.

The notes on what "not seen" proves and on stale checks appear only when a prefix is suggested.

Read the suggestion with its limits in mind:

- **Not seen does not mean unused.** It is one hour, and only tests with path visualization data. A
  route change or a second destination address can use another source.
- The address seen may differ from the one the agent holds if something translates it, for example
  for an agent in a container or behind NAT. This has been tried on one lab network only.
- With the flag, the next plan marks checks already made from that prefix `stale`. They stay in
  Forward until you delete them.
- No flag is suggested while an agent of a selected test is not online.
- A result that cannot be read, or is not read to the end, is reported as such. A rate limit is not
  waited for or retried. At most 20 tests are read in one run, in test ID order, and the warning
  says how many were not read. None of these makes `plan` fail.
- With `--te-replay` nothing is looked up and nothing is suggested: a recording does not hold which
  address a test used.
- Only IP addresses are printed from these results, and `--debug-bodies` does not log their bodies.

### Cloud agents

A cloud agent's traffic starts on the internet. Turning that into a check needs the Forward
network's internet node to be connected to the model, and a verified way to express an internet
source. Neither is established, so these tests are reported and never turned into checks.

## Running it on a schedule

`plan` only reads, so it is safe to schedule and compare. Keep `apply` behind a person who
has read the plan: it needs the digest of exactly what was reviewed.
