All values are invented. The canary of 2026-12-24 with the CLI 0.22.0 recorded these fields, and not the raw text:

- `show.json`: `imageDigest`, `imageRegistryId`, `podId`, and the active status
- `volumes.json`: `attachedInstancesCount`, and `volumeInstances` with the region and the status
- `endpoints.json`: the empty list

Everything else is from the source of the CLI and the description of the API. This includes `get.json` and `missing.json`: the canary recorded only the status 404.
