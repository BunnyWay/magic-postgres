# Large backup and restore test

This package proves a backup and a restore with a large database, for example 80 GB. It uses only a connection text, so it does not depend on the image.

**State:** tested with 142 MB on a local computer, and with 10 GB and 80 GB on Magic Containers. The 80 GB run used only the old image `e8159a0`.

## Small run

```sh
go test ./test/scale/...          # all tests, needs Docker
go test -short ./test/scale/...   # only the tests without Docker
```

`TestSmoke` does a complete run: load, backup, writes, crash, restore, and verification. It writes for 65 seconds after the backup, so it uses the same loss limit as a large run.

`scale preflight -dir D` without a specification starts such a run. It is **local only**:

- The region is `local`, the runtime is `docker`, and the size is 1 GiB at most.
- It needs no budget. The report has `"cost": null` and `"checked": false`: the cost is unknown, and not zero.
- It accepts only a database on this computer, and `plan` refuses.

## What it checks

- **Data:** Postgres makes rows from a seed. They do not compress. Nothing large goes through the network or to a local file.
- **Chunks:** each chunk has 33.5 MB and is one transaction. A stopped load continues with the next chunk.
- **Manifest:** `manifest.json` has the row count and a hash sum for each table and chunk. It stays outside the database. It fits only its own run and specification.
- **Size:** Postgres measures it, without the orders. It must be near `size`: 3%, plus half a chunk. The volume size is not a measurement.
- **Restored copy:** it must have the same data, correct indexes, the system ID of the verified source, and a newer timeline. So nobody can verify the source by mistake.
- **Ready:** `ready` uses the same system ID and timeline. If the old database still answers, `ready` continues to wait. The verified copy must have the timeline that `ready` saw.
- **Writes:** `journal.jsonl` records each order before it goes to Postgres, and then each answer. After the restore, we measure the loss window (RPO). The limit is 1 minute.
- **Order:** the times of all phases must fit together. For example, a backup from before a repeated load does not count.

### When the loss counts as measured

An empty or short test is no proof. All of this is necessary:

- the volume loss is recorded;
- after the backup and until the loss, orders ran for more than 1 minute, with no pause above 5 seconds;
- a confirmed order from after the backup survived, so the change files work;
- no confirmed order is lost that is older than 1 minute;
- no older order is lost while a newer one survived.

### The journal

- **Uncertain orders:** an error or no answer is not a confirmation. These orders count neither for nor against the database.
- **After a crash of the runner:** the text after the last line break does not count, and the next writer removes it.
- **Damage:** each other wrong line stops the command. A damaged journal proves nothing, so repeat the test.
- **Full disk:** the writer stops when it cannot write to the journal. After one failed sync, no worker sends or confirms an order.
- **Verification of the copy:** it refuses while a writer is active, and no writer can start during it.

### Repeated steps

The start of a step removes its old result. So a failed repetition never hides behind an older success. Only the newest attempt counts.

## Run on the platform

### 1. Specification

Each run on the platform needs all fields, at any size. Only `allow_large` is for sizes above 1 GiB. A large local run, and a run with a budget, need all fields too. `preflight` reports all problems at once, and creates nothing on the platform. It refuses this example until you replace the image, the prices, and `spent`. If you do not know all prices, use an allowance.

```json
{
  "size": "80GB",
  "seed": "magic",
  "allow_large": true,
  "disposable": true,
  "region": "DE",
  "runtime": "magic-containers",
  "image": "<name>@sha256:<digest>",
  "source_volume": "120GB",
  "restore_volume": "120GB",
  "volume_speed": "10MB",
  "max_hours": 24,
  "budget": {
    "currency": "USD", "limit": 50, "spent": null,
    "volume_gb_hour": 0, "storage_gb_hour": 0, "compute_hour": 0, "transfer_gb": 0
  }
}
```

- `disposable` confirms two things: the run uses only its own resources, and no customer data. The internal account is good for this.
- `limit` is for this run. It is always necessary.
- `spent` is for all earlier runs, also the open ones. All runs together can cost 500 USD at most.
- `spent_basis` is `measured` or `allocated`. `allocated` is the sum of `estimate.cost` from the reports of all earlier runs. Only a cost from the platform is `measured`.
- `spent_source` tells where the amount comes from. For the first run, use `0`, `allocated`, and "No earlier run."
- A price of zero needs a reason: `"free": {"transfer_gb": "The storage is in the same region."}`.
- `max_hours` is the time limit. After it, no command uses the database, and `plan` refuses. `own`, `found`, `cleanup`, and `report` still work.

#### 80 GB on volumes of 100 GB

A volume of the platform has 100 GB at most, and the usual rule wants 1.5 times the data. `full_volume` replaces this rule with a bound for each part, for exactly 80 GB and 100 GB:

- `lifetime_hours` is `max_hours` and 2 hours or more for the cleanup, and 38 at most.
- `signed_off` tells who accepts this lifetime and the cost, and when.

**Only the [host driver](../manualrestore/host/README.md#80-gb) can do this run**, because it watches the free space. The commands of `scale` refuse it.

#### Allowance

An allowance replaces the prices that you do not know. It is a careful guess for the **whole** run, with the cleanup:

```json
  "budget": {
    "currency": "USD", "limit": 50,
    "spent": null, "spent_basis": "allocated", "spent_source": "",
    "allowance": {"usd": 0, "source": ""}
  }
```

- `source` tells how you found the amount, for example "Twice the cost of a similar app."
- The allowance is the estimated cost of the run. It must fit into `limit`, and with `spent` into 500 USD.
- Leave out an unknown price. A price of zero still needs a reason in `free`.
- The allowance cannot be below the cost from the prices that you give.
- `spent_basis` and `spent_source` are necessary.

`estimate` in `report.json` has the `cost`, and its `basis`: `prices` or `allowance`. `checked` means that the estimate is below the limits, and not that somebody measured it. `preflight` and `report` show the origin of both amounts.

#### Calculated cost

With all prices and no allowance, the cost is the worst case, and not the likely one:

- all resources exist until `max_hours`, and 2 more hours for the cleanup;
- S3 stores 4 times the size, because the change files need more space than the data;
- 8 times the size goes to S3 and back.

### 2. Steps

`scale` is `go run ./test/scale/cmd/scale`. The folder must be outside the repository. Set `SCALE_DSN` to the connection text. No file contains it.

| Step | Command | Phase |
|---|---|---|
| Check, and get the name of the run | `scale preflight -dir D -spec spec.json` | - |
| Record each name, before the creation | `scale plan -dir D -kind app -name <run>-db` | - |
| Create the resource, then record its ID | `scale own -dir D -kind app -id ID -name <run>-db` | - |
| Load. Repeat it after a failure. | `scale load -dir D` | load |
| Wait for the change files | `scale archived -dir D` | archive |
| Verify the source | `scale verify -dir D -as source` | verify source |
| Full backup, with the tool of the image | `scale phase -dir D -name backup -start T1 -end T2 -source "..."` | backup |
| Write during the backup, and for some minutes after it | `scale write -dir D -for 30m -rate 50` | - |
| Stop the database, then directly | `scale lost -dir D` | - |
| Stop `write`, and wait for its end | - | - |
| Delete the volume, and start the restore | `scale ready -dir D` | ready |
| Read the restore log | `scale log -dir D < postgres.log` | transfer, replay |
| Verify the copy | `scale verify -dir D -as restored` | verify restored |
| Result. It fails if a part is missing. | `scale report -dir D` | - |
| Record a resource that has no plan | `scale found -dir D -kind app -id ID -name <run>-x -reason "..."` | - |
| List the resources to delete | `scale cleanup -dir D` | - |

- `write` must still run when the database stops. Record `lost` at most 5 seconds later, or give the moment with `-at`.
- `ready` needs the verified source. `phase -name ready` is not enough for the report.
- Only `archive`, `transfer`, and `replay` can have a reason and no numbers: `scale phase -dir D -name replay -skip "..."`. This is not possible after a failed attempt.
- Several commands can run at the same time. Only one `write` can.

### 3. Rules for the runner

The [host driver](../manualrestore/host/README.md#large-run) does a run with up to 10 GB, and has a plan for 80 GB, but it does not measure the loss. `script.go` has the same steps as scripts for `psql`, because its apps have no address. A complete runner does not exist yet. It must do this:

- **Before each creation:** run `preflight`. Read the free volume size and the region on the same day. Exact prices are not necessary, see "Allowance".
- **Cost:** all runs together cost 500 USD at most. This limit is stronger than the estimate and the limit of a run. Before each creation, add the open estimates to the measured cost. If the platform does not show the cost, use the estimates of all runs. Stop when the sum is above the limit. Never report an estimate as a measured cost.
- **Names:** each resource name starts with the name of the run. Run `plan` before the creation, and `own` directly after it. Use a new name for each repetition.
- **Lost answers:** a resource can exist although its creation failed. `cleanup` lists such names with `?`. Search the platform for this kind and exactly this name. If it exists, record it with `own`. If you find two, record both. This also works after the time limit. Never search with only a part of the name.
- **Resources without a plan:** see "Manual comparison" below.
- **Cleanup:** no command deletes anything. Delete only what `cleanup` lists with an ID, by ID. Compare the name on the platform first. Then prove that nothing is left. Do this also after a failure.
- **Time limit:** the commands stop at `max_hours`, but the resources continue to cost money. Then stop the database, and start the cleanup.
- **Capture:** region, image digest, runtime, CPU and memory limits, and volume size, as the platform reports them. The Postgres settings go into the report automatically.
- **Runner location:** the clock of the runner measures the loss. So the same computer runs `write` and `lost`. The clocks of the platform and the runner can differ by 2 seconds.
- **Evidence:** keep the folder of the run. It has no secrets.

### 4. Manual comparison

Do this at the end of each run, also after the time limit:

1. List all resources of the account on the platform.
2. Compare them with `cleanup`.
3. If a resource is not in `cleanup`, open it on the platform. Compare its name, its creation time, and the app that uses it.
4. If its name starts with the complete name of the run, record it: `own` if `cleanup` shows the name with `?`, and `found` if not. Give the evidence in `-reason`.
5. If it has a different name, no command accepts it. It can belong to somebody else, because the account is not only for this test. Do not change or delete it. If it appeared during the run, ask the owner of the account.
6. Run `cleanup` again. It marks the resources from `found`. Compare each one again before you delete it.

`own` and `found` refuse an ID or a kind with control characters, and one ID with two names. If `cleanup` refuses the whole list, then somebody changed `report.json`. Delete nothing until you know why.

### 5. Not decided

These parts depend on image steps that do not exist yet:

- how to start a backup, and how to read its start and end;
- how to delete the volume and see the restore log on the platform;
- how long a new instance waits for the old owner. This time is now part of the phase `transfer`.

## Expected time for 80 GB

At 10 MB/s, one pass over the data takes 2.2 hours. A run has 8 passes at most, so 18 hours. The estimate does not include the archive queue, the replay, or the wait for the old owner.

## Measured with 142 MB on a local computer

| | `max_wal_size` 64 MB | `max_wal_size` 1 GB |
|---|---|---|
| Change files of the load | 321 MB | 151 MB |

- **64 MB is the Postgres default for change files of 1 MB.** The image must set a larger value. Otherwise, a load writes twice as many changes.
- **The backup waits for all change files of the load.** 80 GB of data gives more than 80,000 files of 1 MB. So run `archived` first, or turn on the backups after the load.
- **The first read of new rows writes them again.** The load prevents this with a `VACUUM (FREEZE)` after each chunk.

## Limits

- The runner needs Linux or macOS, and a local disk for the folder of the run. The locks do not work on all network disks.
- `phase` and `log` trust the times that you give them. The report checks only their order.
- The data does not compress. Real data is often smaller in the backup, so real restores can be faster.
- The standard check in `test/check` also reads all data, several times. For a large database, use this package for the data, and give the check a reason for the part "restore".
