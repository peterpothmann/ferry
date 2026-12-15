<p align="center"><img src="assets/logo.svg" width="140" alt="ferry logo"></p>

`ferry` is a two-pane file manager for the terminal: your computer on the left, a server over SSH/SFTP on the
right. It copies files between both sides like `scp` and shows both directories while you work. Without a
server, both sides show local directories. It is made for daily work between a Windows PC and a Linux cluster.

`ferry` is tested only with Windows on the local side and a Linux cluster as the server. It also builds for
Linux and macOS, but it has not been tested there.

<p align="center"><img src="assets/screenshot.png" alt="ferry with a local directory on the left and a server directory on the right"></p>

## What ferry does

- **Copy and move** files between both sides in the background, with progress. Windows and Linux paths, file
  names that Windows does not allow, and the executable bit of scripts are handled.
- **View files** with syntax highlighting, CSV as a table, JSON, rendered Markdown and a hex view. Up to 9
  files stay open as tabs and show new lines as they are written, like `tail -f`. Long lines can wrap.
- **Edit files** in `ferry` or in your own editor, also directly on the server. Before saving, `ferry` checks
  that no job changed the file in the meantime.
- **Compare and sync** two directories, or keep them in sync with a link. Every file that gets overwritten is
  backed up first.
- **Run commands and shells** on both sides. Server shells keep running in tmux when the connection drops.
- **SLURM jobs** of the day: state, log files, `scancel` and `sbatch`.
- **Find** files by name or content, show **disk usage**, and bring deleted server files back from a **trash**.
- **Reconnect** after a VPN drop or sleep. Tabs, shells and copies continue.

## Install

You need [Go](https://go.dev/dl/) and Git.

```sh
git clone https://github.com/peterpothmann/ferry.git
cd ferry
go install
```

`go install` puts `ferry` into `~/go/bin` (`%USERPROFILE%\go\bin` on Windows).

## Use

```sh
ferry setup cluster   # once per server: SSH config entry, key, first login
ferry cluster         # this directory on the left, the server on the right
ferry                 # both sides local
ferry -demo           # try it without a server
```

| Key             | Action                                       |
| --------------- | -------------------------------------------- |
| `Tab` `←` `→`   | switch side                                  |
| `Enter`         | open a directory or a file                   |
| `Space`         | mark                                         |
| `c` `m`         | copy or move to the other side               |
| `d`             | delete (into the trash)                      |
| `o`             | view a file, then `e` edits it               |
| `s`             | compare and sync both directories            |
| `:` `Ctrl+t`    | run a command, open a shell                  |
| `b`             | bookmarks                                    |
| `,`             | settings                                     |
| `?`             | all keys                                     |
| `q`             | quit                                         |

The [manual](docs/manual.md) describes every key, the settings, sync links and shells.

## License

GPL-3.0, see [LICENSE](LICENSE).
