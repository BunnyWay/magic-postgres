All values are invented. A run on Magic Containers with the CLI 0.22.0 recorded these fields, and not the raw text:

- `show.json`: `imageDigest`, `imageRegistryId`, `podId`, and the active status
- `show.json`, with the CLI 0.25.1: `image` is `OWNER/NAME@sha256:DIGEST`, without the host and the tag
- `show.json`, with the CLI 0.25.1: `regionSettings`, and `overview.regions` with each region and the names of its instances. The name is the `podId`.
- `volumes.json`: `attachedInstancesCount`, and `volumeInstances` with the region and the status
- `endpoints.json`: the empty list

Everything else is from the source of the CLI and the description of the API. This includes `get.json` and `missing.json`: the run recorded only the status 404.
