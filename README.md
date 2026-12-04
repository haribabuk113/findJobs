# findJobs

findJobs is the Go API for Referise, a job portal for candidates and recruiters. It handles job search and posting, profiles and résumés, company membership, applications, wallets, and platform administration. Central IAM handles sign-in. The SvelteKit frontend lives in the companion `IAM_frontend` repository.

## Run locally

Use Go 1.27.3 (from [go.mod](go.mod)) and Docker with Compose. Start IAM first so its Compose network, `iam_default`, exists.

Compose starts PostgreSQL 19.0 on a new volume and the API initializes an empty database from the baseline migrations. See [database setup](docs/KNOWLEDGE.md#fresh-postgresql-19-setup).

```bash
# From the findJobs repository
docker compose -f ../IAM/docker-compose.yml up -d
docker compose up -d --build
curl http://localhost:8081/healthz
curl http://localhost:8081/readyz
```

The API listens on port 8081. `/healthz` checks liveness, and `/readyz` checks PostgreSQL. The API applies the embedded database migrations at startup. Development PostgreSQL 19.0 and Redis are available on loopback ports 5433 and 6379.

From the companion frontend repository, configure its local environment using its example file. Point `BACKEND_URL` to `http://localhost:8081` and configure the IAM app and return URL for local sign-in. Start the frontend with `npm ci` and `npm run dev -- --port 5173`.

Search can be called directly without signing in:

```bash
curl -X POST http://localhost:8081/api/v1/jobs/search \
  -H 'Content-Type: application/json' \
  -d '{"query":"engineer","sort":"newest","page":1,"page_size":20}'
```

Load [sample jobs](migrations/dev_seed/jobs.sql) on a disposable development database if you need results to explore. The [application context](docs/KNOWLEDGE.md) covers the GeoNames import, auth flow, storage, and other configuration.

## Backend HTTP/3

The API serves HTTP/1.1 over TCP by default. To also accept HTTP/3 over UDP on `SERVER_HOST:SERVER_PORT`, set both `SERVER_HTTP3_CERT_FILE` and `SERVER_HTTP3_KEY_FILE` to the paths of a PEM certificate chain and private key. The certificate must cover the hostname used by the HTTP/3 client. Mount the files read-only for a container deployment and restart the API after certificate renewal.

Publish `SERVER_PORT/udp` on the private network when an upstream needs to connect to the API over HTTP/3. Keep TCP available for SvelteKit and health checks. For public browser traffic, the HTTPS edge handles HTTP/3 discovery and fallback. If the edge terminates QUIC and forwards HTTP/1.1, leave the backend HTTP/3 settings unset.

From an authorized network, verify the backend listener with an HTTP/3-enabled curl and the hostname on the certificate. This example uses the default port.

```bash
curl --http3-only --write-out '\nHTTP version %{http_version}\n' https://api.internal.example.com:8081/healthz
```

## Build and test

```bash
go build ./...
go test -count=1 ./...
go vet ./...
```

For database-backed tests, bring up the development stack and let the app apply migrations. The tests default to local development endpoints and may skip when PostgreSQL or Redis is unavailable. Use `POSTGRES_TEST_DSN`, `REDIS_TEST_ADDR`, and `REDIS_PASSWORD` to point the tests at disposable services, then run `go test -count=1 -v ./...` and check the skip output.

To regenerate the [Swagger contract](docs/swagger/swagger.yaml), run `go generate ./cmd`. Route registrations in [the router](internal/application/routers/router.go) and [HTTP handlers](internal/adapters/inbound) reflect current runtime behavior.

## Project documentation

- [Application context and decisions](docs/KNOWLEDGE.md)
- [Production readiness checklist](docs/PROD_READINESS.md)
