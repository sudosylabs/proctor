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
environment example to `proctor.env`, and copy `.env.example` to `.env`.
Prepare the data directory for the runtime user and create a private
`secrets/proctor-bootstrap` file containing the first-administrator bootstrap
secret. Run these commands from the Compose directory:

```sh
docker compose run --rm proctor migrate up
docker compose run --rm proctor config set Server.ListenAddress 0.0.0.0:8065
docker compose run --rm proctor config set Server.PublicURL http://127.0.0.1:8065
docker compose run --rm -T proctor config set Authentication.Bootstrap.Secret < ./secrets/proctor-bootstrap
docker compose up --detach --wait
curl --fail --silent --show-error http://127.0.0.1:8065/health/ready
curl --fail --silent --show-error --location --output /dev/null http://127.0.0.1:8065/
```

The example publishes port 8065 on host loopback. If you change the published
port, use it in the public URL and both host checks. The webapp check follows
the root redirect to the sign-in page. An HTTP public URL must use a loopback
hostname. For a network deployment, set `Server.PublicURL`
to the exact HTTPS address people will use. Terminate TLS at a reverse proxy
that can reach the loopback binding, or configure the built-in TLS listener
and adapt the Compose health check for HTTPS. See the TLS guide for both
configurations.

Installations with multiple nodes must use S3. Set
`PROCTOR_CLUSTER_ADVERTISE_ADDRESS` on nodes that need an explicit Memberlist
endpoint.

See [configuration and secrets](../docs/public/operator/configuration-and-secrets.mdx)
and [TLS and reverse proxies](../docs/public/operator/tls-and-proxy.mdx).
