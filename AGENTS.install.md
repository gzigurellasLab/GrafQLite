# GrafQLite binary installation for agents

This is the focused installation runbook for making the GrafQLite `gql`
executable available on the operating system. Run the commands from the
repository root. It is not a development or test guide.

## Prerequisite

Install Go 1.26.12 or newer. Node.js, npm, Python, Docker, and Chromium are not
required to build and install the CLI binary.

## Per-user installation

Install `gql` into the current user's local executable directory:

```sh
./tools/install.sh
```

The default destination is `~/.local/bin/gql`. The installer creates the
directory if needed and prints a `PATH` export when `~/.local/bin` is not yet
available in the current shell.

To choose another per-user directory:

```sh
./tools/install.sh --prefix "$HOME/.local/bin"
```

## System-wide installation

To make the command available to all users, install it into a directory already
used by the system `PATH`, for example:

```sh
sudo ./tools/install.sh --prefix /usr/local/bin
```

The installer builds the binary first and then installs it as an executable at
`PREFIX/gql`. It does not install a global Go package, frontend dependencies,
databases, or services.

## Verify

```sh
gql version
```

If the shell cannot find `gql`, open a new shell or add the reported install
directory to `PATH`, for example:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

## Optional MCP integration

MCP is included in the `gql` binary; there is no separate MCP package to
install. Start the stdio server with a database path:

```sh
gql mcp /absolute/path/to/memory.gqlite
```

Add that command to the MCP client's configuration. The exact configuration
file is client-specific; the usual shape is:

```json
{
  "mcpServers": {
    "grafqlite": {
      "command": "gql",
      "args": ["mcp", "/absolute/path/to/memory.gqlite"]
    }
  }
}
```

Use an absolute path to `gql` instead of `"gql"` when the host does not inherit
the user's `PATH`. The server exposes `run_cypher` and `graph_stats` over stdio.

## Optional Pi package

When the user runs the [Pi](https://pi.dev) harness, install the memory package
after installing `gql`:

```sh
pi install ./pi
```

For the published package, use:

```sh
pi install npm:gqlite-pi-memory
```

The package uses `gql` from `PATH`. If Pi runs with a restricted environment,
point it explicitly to the installed binary:

```sh
PI_MEMORY_GQL="$(command -v gql)" pi
```

The default Pi database is `~/.pi/memory/memory.gqlite`. Set `PI_MEMORY_DB` to
override it. The package provides `memory_remember`, `memory_recall`,
`memory_query`, and the `/memory` command.
