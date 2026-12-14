# Puppet

Puppet publishes local HTTP applications through reverse SSH tunnels. Routes expire after 24 hours. Register the same prefix again to renew it for another 24 hours.

## Server setup

Copy this project to your server, for example to `/opt/puppet`. Run the following commands as the user who will open the SSH tunnels. Setup uses Make and OpenSSL. Deployment requires Docker with Compose.

```sh
cd /opt/puppet
make install
make deploy
```

`make install` creates the `tunnels` directory and generates a random `PUPPET_TOKEN` in `.env` if that file does not exist. `make deploy` runs setup, then starts the container from the published GitHub Container Registry image.

By default, Puppet is available at `http://127.0.0.1:8080` on the server. Set `PUPPET_PORT` in `.env` to change the host port. For public HTTPS, configure your domain and point your reverse proxy at this address. If your proxy runs in Docker, connect it to the Compose project's network and use `http://puppet:8080` as the upstream.

## Publish a local application

To publish a local application on port `3000` under `/demo/`, open a reverse tunnel:

```sh
ssh -NT -o ExitOnForwardFailure=yes \
  -R /opt/puppet/tunnels/route-demo.sock:127.0.0.1:3000 user@vps
```

Use your SSH destination and the project's path on the server. In another terminal, set `PUPPET_TOKEN` to the same value as on the server and register the route using your public domain:

```sh
curl -fsS https://puppet.example.com/_puppet/register \
  -H "Authorization: Bearer $PUPPET_TOKEN" \
  --data-urlencode 'prefix=demo'
```

A request to `https://puppet.example.com/demo/api` reaches the application as `/api`. To register a default route, use `root.sock` in the SSH command and send `prefix=` in the registration request. The default route handles paths without an active named route and forwards their full paths. An active named route with a disconnected tunnel returns `503`. A request without a matching registration returns `404`.

If a disconnected SSH session leaves a socket file behind, OpenSSH may refuse to forward to the same path again. Remove the stale socket after the old tunnel stops, or enable `StreamLocalBindUnlink yes` in the server's `sshd` configuration for the tunnel user.
