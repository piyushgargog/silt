# Your first project

Silt keeps tasks and file history on your computer. Try this walkthrough in a new folder so your first snapshot contains only the files you choose.

## Install the CLI

If you have Node.js and npm, run these commands. The [installation guide](install.md) covers Windows Setup, shell scripts and other package managers.

```sh
npm install -g siltpm
siltpm --version
siltpm --help
```

If npm skips the binary download, follow the [installation checks](install.md#troubleshoot-a-missing-npm-binary) before continuing.

## Set up a workspace

```sh
mkdir atlas
cd atlas
siltpm init atlas
siltpm add "Map the trail"
siltpm ready
```

The first task in a new project is T1. Add a file called `route.txt` with a few notes about the route.

## Save your work

```sh
siltpm snap status
siltpm snap save "First route" --task T1
siltpm snap log
```

Edit the file and run `siltpm snap diff` to see what changed. Each snapshot captures eligible files in the folder without needing Git. Set `.siltpmignore` (and optional `.siltpmattributes`) rules before saving sensitive or binary files.

## Pick up where you left off

```sh
siltpm resume
siltpm context T1 --json
siltpm done T1
```

Use [version control](vcs.md) to explore lanes, [agents](agents-and-mcp.md) to delegate the next task, or [team sync](team-sync.md) to share project updates.