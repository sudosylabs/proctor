# Run a Proctor release

Set the shared `PROCTOR_DATABASE` URL and a canonical 32-byte
`PROCTOR_SETTINGS_KEY` in a private environment file. Generate the
settings key once per installation with `openssl rand -base64 32`.
Back it up separately from PostgreSQL. Without it, stored secrets are lost.

## Systemd

Install the release in `/opt/proctor`. Place the environment in
`/etc/proctor/proctor.env` with permissions restricted to the service
administrator. Use the same environment for recovery commands. Before the
first start, configure a state directory writable by the service user.

```sh
proctor migrate up
proctor config set VFS.Local.Root /var/lib/proctor
proctor config set Authentication.Bootstrap.Secret < /run/secrets/proctor-bootstrap
systemctl enable --now proctor
```

## Compose

Choose a tag and digest for `PROCTOR_IMAGE_REF`. Copy the supplied
environment example to `proctor.env`. Prepare the data directory for the
runtime user. Initialize the database and bind the HTTP listener to the
container interface before starting the service.

```sh
docker compose run --rm proctor migrate up
docker compose run --rm proctor config set Server.ListenAddress 0.0.0.0:8065
docker compose up --detach --wait
```

Keep the public port behind a TLS proxy for a network deployment. Installations
with multiple nodes must use S3. Set `PROCTOR_CLUSTER_ADVERTISE_ADDRESS` on
nodes that need an explicit Memberlist endpoint.

See [configuration and secrets](../docs/public/operator/configuration-and-secrets.mdx)
and [TLS and reverse proxies](../docs/public/operator/tls-and-proxy.mdx).
