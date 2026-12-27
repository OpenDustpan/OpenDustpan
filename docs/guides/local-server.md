# Start a local server for these guides

This guide shows how to start a server on your machine, and where `$SERVER`,
`$TOKEN`, `$CSRF` and `session.txt` come from. The other guides use these
names in their commands. Do not use this server in production. For a trial
with no key and no certificate, see [Run a trial server](dev-server.md).

## What you need

- A built `opendustpan` binary on your `PATH`. No release exists yet, so build
  it from a checkout: `go build -o /var/tmp/opendustpan ./cmd/opendustpan`.
- OpenSSL, curl and jq.

## Start the server

The server needs a key-encryption key, a database, a certificate and the
public URL. The public URL turns on the password sign-in. These commands make a
new directory with a new SQLite database and start the server on loopback,
with HTTPS:

```sh
mkdir -p dustpan-local/data && chmod 700 dustpan-local/data && cd dustpan-local
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 \
  -subj /CN=localhost -addext subjectAltName=DNS:localhost,IP:127.0.0.1 \
  -keyout data/key.pem -out data/cert.pem
opendustpan key generate --out data/kek
export DUSTPAN_ADMIN_TOKEN=$(openssl rand -hex 32)
opendustpan serve \
  --listen 127.0.0.1:8443 \
  --public-url https://localhost:8443 \
  --database sqlite:data/dustpan.db \
  --key-encryption-key-file data/kek \
  --tls-cert data/cert.pem --tls-key data/key.pem > serve.log 2>&1 &
echo $! > serve.pid
for i in $(seq 30); do
  curl -fsS --cacert data/cert.pem https://localhost:8443/health/ready && break
  sleep 1
done
```

The last command waits up to 30 seconds and prints the answer of the ready probe. If it prints no answer, read `serve.log`. Keep `data/kek`: a lost key
loses every secret. The directory `data` holds the database and the key.

## Set `$SERVER` and `$TOKEN`

`$SERVER` is the public URL. `$TOKEN` is the bootstrap admin token, the value
of `DUSTPAN_ADMIN_TOKEN` that you set before the start:

```sh
SERVER=https://localhost:8443
TOKEN=$DUSTPAN_ADMIN_TOKEN
export CURL_CA_BUNDLE=$PWD/data/cert.pem
```

`CURL_CA_BUNDLE` makes curl trust the test certificate, so the commands of the
other guides work with no `--cacert`. The first command of this guide used
`--cacert` because the variable was not set yet.

The bootstrap admin token does the admin work that needs no fresh sign-in. It
cannot make a grant, because each change of a grant needs a console session.

## Get a console session

A command that needs a fresh sign-in answers `403` with the error code
`mfa.fresh-step-required` for an access token. An access token never gives a
fresh sign-in. For these commands, sign in as a local user. The steps below
make the first administrator and a session, with the same commands as
[Make the first administrator](first-administrator.md).

Make a local user, and set its password with the set-up code:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H "Content-Type: application/json" \
  -d '{"userName":"alice","displayName":"Alice Example","reason":"local trial"}' \
  "$SERVER/api/dustpan/v1/local-users" > user.json
PRINCIPAL=$(jq -r .principal user.json)
curl -sS -X POST -H "Content-Type: application/json" \
  -d "$(jq -n --arg c "$(jq -r .setUpCode user.json)" \
        '{oneTimeCode:$c,password:"correct horse battery staple 42"}')" \
  "$SERVER/api/dustpan/v1/local-users/redeem"
```

Ask for the one-time code of the first administrator, then sign in. The sign-in
keeps the session cookie in `session.txt`:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -sS -X POST -H @- \
  -H "Content-Type: application/json" \
  -d "{\"principal\":\"$PRINCIPAL\",\"reason\":\"first administrator of the local server\"}" \
  "$SERVER/api/server/first-administrator" > admin-code.json
curl -sS -c session.txt -X POST -H "Content-Type: application/json" \
  -d '{"userName":"alice","password":"correct horse battery staple 42"}' \
  "$SERVER/api/dustpan/v1/sign-in/password"
CSRF=$(curl -sS -b session.txt "$SERVER/api/server/session" | jq -r .csrfToken)
```

Send the code in the session. The write needs the cookie, the header
`X-Dustpan-Csrf` and the header `Origin`:

```sh
curl -sS -b session.txt -X POST \
  -H "Origin: $SERVER" -H "X-Dustpan-Csrf: $CSRF" \
  -H "Content-Type: application/json" \
  -d "{\"code\":\"$(jq -r .code admin-code.json)\"}" \
  "$SERVER/api/server/first-administrator/redeem"
```

The answer has the role `site-administrator`. Now `session.txt` and `$CSRF`
work for each command that needs a fresh sign-in. The session ends after
12 hours. Sign in again to get a new `$CSRF`.

## Stop the server

```sh
kill "$(cat serve.pid)"
```

The directory `dustpan-local` keeps the database. To start again with the
same data, set a new `DUSTPAN_ADMIN_TOKEN` and run the `serve` command again.
The first administrator stays, so sign in with the password. To start with no
data, delete the directory.
