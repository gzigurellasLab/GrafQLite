#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
cd "$ROOT"

# Security invariants that must remain visible in source and executable tests.
grep -Eq '^[[:space:]]*MinVersion:[[:space:]]+tls\.VersionTLS12,$' cmd/graphdb/main.go
grep -Eq '^[[:space:]]*Password[[:space:]]+string `json:"-"`$' internal/boltserver/server.go
grep -Fq 'refusing unauthenticated non-loopback Bolt bind' cmd/graphdb/main.go
grep -Fq 'subtle.ConstantTimeCompare' internal/boltserver/server_connections.go

go test ./cmd/graphdb ./internal/boltserver -count=1 -run 'Test(ValidateServeSecurity|ConfiguredUsers|ConfiguredUsersComposeRolesForOnePrincipal|AuthCatalog|CurrentUserPasswordChangeRequiredWorkflow|BoltAuthentication|TLS|.*Role.*|.*Password.*)'

echo "Bolt security gate: PASS"
