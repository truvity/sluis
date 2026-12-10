# Connect PostgreSQL with short-lived client certificates

Reach PostgreSQL with a client certificate from OpenBAO's PKI engine instead of a password. See [OpenBAO](openbao.md) and the [wrapper reference](../../../reference/sluis/sluisctl-wrappers.md#pg--psql-a-postgres-client-certificate-then-a-command).

## Before you start

- `PGSSLROOTCERT` defaults to `--server-roots`, `$SLUISCTL_PG_ROOTS`, `$BAO_CACERT`, then the saved [trust roots](../../../reference/sluis/sluisctl.md#trust-roots).
- PostgreSQL ignores revocation unless `ssl_crl_file` or `ssl_crl_dir` is set. A certificate works until it expires, so keep `max_ttl` short.
- PostgreSQL 18 native OAuth does not work: the issuer serves no device authorization grant.

## 1. Run a command with a certificate

```sh
sluisctl psql --address https://openbao.example:8200 -ns staging -- -h db.example -d orders
```

`sluisctl` exchanges your sign-in for the `openbao` audience (`--audience`) and logs in to the `jwt-roster` mount in `-ns`. `--login-ns` logs in at a [parent namespace](openbao.md#logins-at-a-parent-namespace). It then generates an ECDSA P-384 key locally and calls `pki/sign/<role>` (`-role`, default `db-client`). The key never leaves your machine.

The common name is your identity unless `--common-name` overrides it. A cached certificate is reused while it has five minutes of life left. The files `client.crt`, `client.key` and `client-ca.crt` are `0600` under `<config>/credentials/<address-hash>/<ns>/<role>/`. The command then runs with libpq variables set:

| Variable | Value |
|---|---|
| `PGSSLCERT`, `PGSSLKEY` | the certificate and key, always |
| `PGUSER` | the certificate's common name |
| `PGSSLMODE` | `verify-full` |
| `PGSSLROOTCERT` | The server-roots bundle; with none known, `client-ca.crt`; skipped when neither exists |

`sluisctl` sets the last three only when you have not: `-U`, `user=` or a service file wins. Other arguments pass through.

## 2. Commit a service file

Commit a secret-free `pg_service.conf` and point `PGSERVICEFILE` at it from `devbox.json` or `.envrc`.

```ini
# pg_service.conf, committed
[orders]
host=db.example
port=5432
dbname=orders
sslmode=verify-full
```

```sh
export PGSERVICEFILE=$PWD/pg_service.conf
sluisctl psql --address https://openbao.example:8200 -ns staging -- service=orders
```

`sluisctl` never writes this file; it adds the certificate through the environment.

### When the server has a CA of its own

Name the cluster's CA; `verify-full` checks `host`:

```ini
[orders]
# The cluster's CA from a certificate-only copy, never the issuer's secret (it holds the key).
# While the cluster moves to a new CA: one bundle with the old roots and the new CA.
sslrootcert=/path/to/orders-server-ca.crt
# A name the certificate carries: for CloudNativePG, the cluster's -rw, -ro or -r service host.
host=orders-rw.db.example
# Where that name does not resolve: kubectl -n orders port-forward svc/orders-rw 5432:5432
hostaddr=127.0.0.1
port=5432
dbname=orders
sslmode=verify-full
```

## 3. Grant access

OpenBAO policy gates access on the `groups` claim of the exchanged token. One group names one thing that may be minted ([OpenBAO policy](openbao.md#1-declare-the-policy)).

```yaml
groups:
  staging:db:orders:client: { members: [team-eng@example.com] }
clients:
  openbao:
    kind: exchange
    requires: [staging:db:orders:client]
```

The PKI role's `ttl` and `max_ttl` set the lifetime; no flag does. See [OpenBAO manager side](openbao.md#2-configure-the-manager).

## 4. Configure the server

Trust the role's CA and map the common name to a database role: [Configure PostgreSQL](postgresql-server.md).

## Verify

```sh
sluisctl psql --address https://openbao.example:8200 -ns staging -- -h db.example -d orders -c 'select current_user'
```

It prints your database role: the common name, or `-U`.

Decided in: [ADR 0013](../../../decisions/0013-openbao-access-through-the-bao-cli.md).
