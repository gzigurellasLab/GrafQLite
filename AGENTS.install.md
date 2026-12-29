# GrafQLite binary installation for agents

This is the focused installation runbook for making the GrafQLite `gql`
executable available on the operating system. Run the commands from the
repository root. It is not a development or test guide.

## Download a release

Each [GitHub release](https://github.com/gzigurellasLab/GrafQLite/releases) has
static `gql` binaries for Linux on x86-64 (`amd64`) and ARM64 (`arm64`). They do
not need Go. Set the version to install, then download the archive for this
machine, verify it, and install it:

```sh
version=0.1.1
case "$(uname -m)" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
name="gql-$version-linux-$arch"
url="https://github.com/gzigurellasLab/GrafQLite/releases/download/v$version"
curl -fLO "$url/$name.tar.gz" -O "$url/SHA256SUMS"
sha256sum --check --ignore-missing SHA256SUMS
tar -xzf "$name.tar.gz"
mkdir -p ~/.local/bin
install -m 0755 "$name/gql" ~/.local/bin/gql
```

Stop if `sha256sum` does not print `OK`. Then continue with
[Verify](#verify). On other systems, or without a release, build `gql` as
described below.

## Prerequisite for building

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
