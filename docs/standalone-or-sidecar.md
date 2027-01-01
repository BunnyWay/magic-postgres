# Standalone or sidecar deployment

Choose the deployment model by where the database clients run.

For both options, run one instance per app with its own persistent volume.
Scaling the app gives each new instance an empty volume. These databases are independent. Scaling does not create read replicas.
For read-only queries on a copy, [deploy a second app as a replica](read-only-replica.md). See the [test results](test-results.md#tested-on-magic-containers).
This release has no failover. If PostgreSQL restarts, your app must reconnect.

| Deployment | Client connection | App lifecycle |
|---|---|---|
| Standalone database | External clients use an Anycast endpoint and TLS | You can update the database independently of the client app. |
| Sidecar database | Containers in the same app connect to `localhost:5432` | Updating the app can also restart PostgreSQL. |

## Standalone database

Follow the [quick start](../README.md#quick-start) to deploy a database and connect with psql.
The quick start publishes the database and starts with backups disabled.
Before storing application data, [restrict client addresses](firewall-allowed-ips.md) and [enable backups](magic-containers.md#turn-on-backups).

## Database beside your app

Follow the [sidecar deployment procedure](magic-containers.md#your-app-and-the-database-sidecar) to configure both containers and their shared app.
The database needs no public endpoint for local clients. Give the application its own database role.
If the application serves HTTP, publish its [web endpoint](magic-containers.md#a-public-endpoint-for-your-app) separately.
