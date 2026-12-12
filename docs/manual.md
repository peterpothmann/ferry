# ferry manual

All keys and settings. The [README](../README.md) covers installation and the start.

## Setup

`ferry setup cluster` prepares a server: an entry in `~/.ssh/config`, an SSH key, a first login (password or
2FA), and the key on the server. Running it again changes nothing that is set up already.

`ferry` logs in with the SSH agent, key files, 2FA or a password, and reads `HostName`, `User`, `Port`,
`IdentityFile` and `ProxyJump` from `~/.ssh/config`. `ProxyCommand` is not supported.

`ferry` without a host shows local directories on both sides. Sync (`s`) and links (`Ctrl+l`) need a server.

## File panes

| Key | Action |
| --- | --- |
| `←` `→` `Tab` | other side |
| `↑↓` `PgUp` `PgDn` `Home` `End` | move |
| `Enter` `Backspace` | open, up one level |
| `Space` `Ins` `a` `+` | mark, mark and go on, all or none, by pattern (`*.nc`) |
| `c` `m` | copy, move to the other side |
| `Ctrl+c` `Ctrl+x` `Ctrl+v` | copy, cut, paste files in any directory |
| `d` `Del` | delete into the trash, `p` in the question deletes permanently |
| `Ctrl+z` | bring the last server delete back |
| `n` `f` `r` | new directory, new file, rename |
| `o` | view a file as a tab, open images, PDF and Office files in their app |
| `p` | open in the program of the system |
| `y` | copy the paths of the marked entries |
| `/` `g` `~` | jump to a name, type a path, home |
| `u` `.` `Ctrl+r` | sort, hidden files, reload |
| `b` `1`–`9` | bookmark list, jump to a bookmark |
| `=` | the matching directory on the other side |
| `s` | compare and sync |
| `:` `Ctrl+t` | run a command, open a shell |
| `Ctrl+s` `t` | back to the last shell, list of shells |
| `Ctrl+f` | find names, or with `Tab` text in files |
| `Ctrl+b` | SLURM jobs |
| `Ctrl+u` | disk usage of the directories |
| `Ctrl+p` | running copies and moves |
| `Ctrl+d` | server trash |
| `Ctrl+l` | sync links |
| `,` `?` | settings, help |
| `Esc` `q` | unmark or quit, quit |

Lowercase letters act on files, `Ctrl` with a letter opens a tool, and the same key closes it. In every
list `Enter` does the main thing and `Esc` closes it.

The VS Code terminal keeps `Ctrl+f`, `Ctrl+p` and some other keys for itself. With
`"terminal.integrated.sendKeybindingsToShell": true` in the VS Code settings they reach `ferry`.

- **Copy and move** run in the background. `ferry` asks only before it overwrites or moves. Names that Windows
  does not allow are changed on download (`plot:v2?.txt` → `plot_v2_.txt`), and `ferry` reports each change.
  Scripts keep their executable bit.
- **Delete** moves local files to the recycle bin. On the server it moves them to `.ferry-trash` on the same
  file system. `ferry` empties deletes older than 7 days (`trash_days`) when it starts.
- **Bookmarks** can pair a local and a server directory. `=` then opens the matching directory on the other
  side, also for subdirectories. The last line of the bookmark list saves the two current directories.
- **The panes reload by themselves**, every second locally and every 3 seconds on the server.
- **The bottom line** shows the free space, or your quota if the server has `mmlsquota`.

Inside the tools:

| Tool | Keys |
| --- | --- |
| `Ctrl+f` find | `Enter` go to the hit, `o` open it |
| `Ctrl+b` jobs | `←` `→` other day, `Enter` job directory, `o` `O` output / error log as a tab, `g` log directory, `x` `scancel`, `n` `sbatch` |
| `Ctrl+d` trash | `Space` `a` mark, `Enter` bring back, `d` delete permanently |
| `Ctrl+p` transfers | `x` cancel |

## Viewer

| Key | Action |
| --- | --- |
| `↑↓` `PgUp` `PgDn` | scroll |
| `Home` `End` `g` `G` | start, end. A file larger than 4 MB (`viewer_max_bytes`) loads that part |
| `←` `→` | scroll sideways, with several tabs `Shift+←→` |
| `w` `Alt+z` | wrap long lines onto the next rows, or one row per line again |
| `←` `→` `Tab` `1`–`9` | other tab, with several tabs |
| `/` `Ctrl+f`, `n` `N` | search, next / previous match |
| `Shift+↑↓` or drag, `y` | mark lines, copy them (without marks: everything) |
| `F` | follow the file like `tail -f`, on by default |
| `m` | Markdown rendered or as source |
| `e` | edit the file |
| `x` | close the tab |
| `Esc` | back to the panes, the tab stays open |

Up to 9 files stay open as tabs. A tab in the background that grew is marked with ●. CSV shows as a table,
JSON pretty-printed, binary files as hex, NetCDF files as their header (`ncdump -h`).

## Editing

`e` in the viewer edits the file inside `ferry`, on the server directly. `p` opens it in an editor program
(`editor` in the config). A server file then goes to a temporary copy, and each save uploads it.

Before saving, `ferry` checks that nobody changed the file since it was opened. If someone did, it asks:
overwrite, keep both (yours as `name.conflict-<time>.ext`), or show the differences. An overwritten server
version goes to the backup directory first.

| Key | Action |
| --- | --- |
| `Shift` + arrows, drag | mark text |
| `Ctrl+a` `Ctrl+c` `Ctrl+x` `Ctrl+v` | mark all, copy, cut, paste |
| `Ctrl+z` `Ctrl+y` | undo, redo |
| `Ctrl+f`, `Ctrl+↓` `Ctrl+↑` | find, next / previous match |
| `Ctrl+b` | replace: `y` this one, `n` skip, `a` all remaining |
| `Ctrl+s` | save |
| `Alt+z` | wrap long lines, or one row per line again |
| `Esc` | close, asks about unsaved changes |

The editor takes UTF-8 text up to 1 MB, line endings stay as they were.

## Compare and sync

`s` compares the local and the server directory with all subdirectories. `ferry` remembers the state after
each sync, so it knows which side changed. It does not decide by the newer timestamp. A file changed on both
sides is a conflict.

| Key | Action |
| --- | --- |
| `→` `←` | copy in this direction |
| `x` | delete (files on one side only) |
| `b` | keep both versions |
| `Space` | skip |
| `d` `Enter` | show the differences |
| `a` | apply everything, after a summary |
| `A` | apply only new and changed files |
| `r` | compare again |

Nothing is written before you confirm the summary. Every overwritten or deleted file is backed up first. A
file that changed since the comparison is skipped.

## Sync links

A link keeps a local and a server directory in sync while `ferry` runs. `Ctrl+l` then `n` creates one for
the two current directories. A link copies up (local → server), down, or both ways, and deletions only if
you switch them on.

| Key | Action |
| --- | --- |
| `Enter` | comparison of this link, to decide conflicts |
| `Space` | pause or resume |
| `t` | change the direction |
| `x` | deletions on or off |
| `r` | sync now |
| `a` | apply a sync that waits for your OK |
| `d` | remove the link (no file is touched) |

- A file is copied only after it stayed unchanged for 3 seconds.
- A link asks before it overwrites more than 20 files on one side. It holds deletions back if more than
  half of a side would go.
- After a git branch change the link waits for `a`.
- `ferry watch cluster` runs the links without the file manager.

## Commands and shells

`:` runs one command in the directory of the active side, on the server with `bash -lc`. The output opens in
the viewer, `Ctrl+c` stops the command.

`Ctrl+t` opens a shell, locally PowerShell, on the server your login shell. Shells keep running in the
background.

| Key in a shell | Action |
| --- | --- |
| `Ctrl+s` | back to `ferry` |
| `Ctrl+→` `Ctrl+←` | next / previous shell |
| `Ctrl+t` | new shell |
| `Ctrl+k` | keep this server shell after `ferry` closes |
| `Shift+↑`, then `Shift+↑↓` and `y` | mark lines of the output and copy them |

If the server has `tmux`, server shells survive a lost connection, and kept shells come back at the next
start. The keys are set in `[shell_keys]`.

## When the connection breaks

`ferry` notices a lost connection within 35 seconds and connects again by itself, `Ctrl+r` tries at once. If
the login needs a password or 2FA, `ferry` asks for it. Tabs, links and shells stay. Interrupted copies continue
and skip the files that arrived completely.

## Configuration

`,` opens the config file (`%AppData%\ferry\config.toml`, `~/.config/ferry/config.toml` on Linux) in the
editor. `Ctrl+s` applies it at once. `ferry` writes bookmarks, links and sort orders into the same file.

```toml
theme = "dark"               # or "light"
show_hidden = false
sort = "name"                # name, size, date, ext; "-date" reverses
viewer_max_bytes = 4194304   # the viewer loads at most this much
viewer_style = "monokai"     # colors of source code
wrap = false                 # true: long lines wrap in the viewer and the editor
remote_shell = "bash -lc"    # wrapper for ":" on the server
sync_ignore = [".git", "__pycache__", "*.pyc"]
auto_refresh = true          # the panes reload by themselves
trash_days = 7               # 0 = never empty the server trash
server_shell_tmux = true
# editor = ["code"]          # program for p

[keys]                       # other keys for actions of the panes
sort = "s"
sync = "w"

[colors]                     # ANSI 256 number or hex
dir = "#005fd7"

[[bookmarks]]
name = "model"
key = "1"
host = "cluster"
local = 'C:\Users\me\model'
remote = "/work/me/model"
```

`,` shows every action under `[keys]` with its current key.

## Development

```sh
go test ./...
```

`ferry -demo` runs against an in-memory server with sample files.
