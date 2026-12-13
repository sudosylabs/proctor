# Run a Proctor release

Set the shared `PROCTOR_DATABASE` URL and a canonical 32-byte
`PROCTOR_SETTINGS_KEY` in a private environment file. Generate the
settings key once per installation with `openssl rand -base64 32`.
Back it up separately from PostgreSQL. Without it, stored secrets are lost.

## Verify the release

Download the assets for the intended version. Use the public key and compare
its fingerprint against a trusted copy of the
[Proctor security policy](../SECURITY.md) before installing.

```sh
openssl pkey -pubin -in proctor-release.pub -outform DER | openssl dgst -sha256
cosign verify-blob --key proctor-release.pub --insecure-ignore-tlog \
  --bundle SHA256SUMS.sigstore.json SHA256SUMS
sha256sum --check --strict SHA256SUMS
# For container deployments, verify the image before setting PROCTOR_IMAGE_REF.
cosign verify --key proctor-release.pub --insecure-ignore-tlog "$(cat image-digest.txt)"
```

## Systemd

Install the release in `/opt/proctor`. Use `deploy/compose/proctor.env.example`
as the template for
`/etc/proctor/proctor.env`, owned by root with mode `0600`. The systemd
manager reads that file and starts Proctor as the dedicated `proctor` user.
Create the service account and prepare its state directory before first use.
Run these commands in a root shell so the redirection can read the bootstrap
secret:

```sh
install -d -o proctor -g proctor -m 0700 /var/lib/proctor
proctor_host() {
  systemd-run --wait --pipe --collect --uid=proctor --gid=proctor \
    --property=EnvironmentFile=/etc/proctor/proctor.env \
    --working-directory=/opt/proctor /opt/proctor/proctor "$@"
}
proctor_host migrate up
proctor_host config set VFS.Local.Root /var/lib/proctor
proctor_host config set Authentication.Bootstrap.Secret < /run/secrets/proctor-bootstrap
systemctl enable --now proctor
```

Use the same service identity and environment for host recovery commands.

## Compose

Copy `deploy/compose/compose.yaml`, `deploy/compose/proctor.env.example`
and `deploy/compose/.env.example` to a private, writable directory.
Set `umask 077` and copy `proctor.env.example` to `proctor.env` and
`.env.example` to `.env`. Replace the placeholders and pin the verified tag
and digest in `PROCTOR_IMAGE_REF`.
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
