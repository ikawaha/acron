# Raycast (macOS)

From [Raycast](https://www.raycast.com/), you can see what the summary page of the dashboard (`#compact`) shows (`raycast/`, an extension of Raycast). Open "Summary" (acron) in Raycast.

## Install

```sh
acron raycast   # import the extension into Raycast (needs Node.js 22 or later)
```

- `acron install` (and [install.sh](install.md#in-one-line-macos-and-linux)) asks whether to import the extension when Raycast is installed (`/Applications/Raycast.app` or `~/Applications/Raycast.app`); the default is no. When Raycast has the extension already, it asks whether to import the one of this version again. When it does not run on a terminal, it does not ask, and tells you of `acron raycast`. You can import it later with `acron raycast` too
- The extension is in the binary of acron. `acron raycast` writes it to a temporary directory, imports it into Raycast with `npm ci` and `ray develop`, and removes what it wrote. Raycast keeps the extension built in `~/.config/raycast/extensions/acron`. It is not in the Raycast Store
- It looks for Node.js 22 or later: the `node` in `PATH`, then nodebrew, nvm and Homebrew. `npm ci` downloads the packages
- When you update acron, import it again with `acron raycast`
- The extension (`raycast/`) is under the MIT license, as the extensions of Raycast are (`raycast/LICENSE`). The rest of acron is under AGPL-3.0-only

## What it shows

| Section | What |
|---|---|
| To see to | The jobs failed, blocked or overdue, and why (a failure marked as handled is not there) |
| Running | How long it has run, the progress toward how long the runs usually take (the icon), "about … left", "longer than usual" |
| Queue | The runs waiting, why, how long they have waited, their deadlines. In the title, the slots of the groups in use |
| Next | The next 8 runs, their schedules, how long they usually take |
| Recent events | The events of 24 hours. The ones not seen yet have a filled mark |

- On top, as on the summary page: the scheduler stuck, and the job files that cannot be used
- The dropdown at the right of the search bar switches to the jobs in a state (failed, blocked, overdue, running, queued), with their numbers
- While it is open, it reads them again every 5 seconds. It speaks the language of the daemon (`lang`)

## Actions

| Key | Action |
|---|---|
| Enter | Show the job (its latest run and the output, its state, schedule, next run, usual duration) |
| ⌘O | Open the job in the dashboard (the extension logs in) |
| ⌘⇧O | Open the overview of the dashboard |
| ⌘⇧R | Run now |
| ⌘D | Mark the failure as handled (with a note, if you like; see [Marking a failure as handled](jobs.md#marking-a-failure-as-handled-acknowledge)) |
| ⌃X | Stop the run going on, or cancel the runs waiting (after a confirmation) |
| ⌘⇧D | Mark the events as seen (on an event; Raycast keeps it) |
| ⌘⇧C | Copy the name of the job |
| ⌘R | Reload |

## How it connects

The extension calls the REST API of the daemon over the socket in the data directory (`~/.acron/acron.sock`), as the CLI and the app do. No token or login is needed.

- The data directory is a preference of the extension (Data Directory). Its default is the data directory (`ACRON_HOME`) of the acron that ran `acron raycast`
- The clients in Go ask the OS whether the process on the socket runs as the same user. Node cannot, so the extension makes sure, before it connects, that the data directory is yours and closed to other users (0700), and does not connect otherwise
- Over the socket, anything can be done, so the extension does only the actions above (it does not create, change or delete jobs)
