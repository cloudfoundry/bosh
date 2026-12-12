# Migrating from bosh postgres jobs to cloudfoundry/postgres-release

The `postgres` and `postgres-13` jobs and the `postgres-15` package are removed
from the bosh release. PostgreSQL is now provided by
[cloudfoundry/postgres-release](https://github.com/cloudfoundry/postgres-release).

> **Warning:** Swapping the job in your manifest is not enough. The bosh job
> keeps its data in `/var/vcap/store/postgres-15`. postgres-release only looks
> in `/var/vcap/store/postgres/`, and creates a new, empty database if it finds
> nothing there. Migrate the data first.

## Before you upgrade

The migration script, `bin/migrate-to-postgres-release`, is part of the bosh
`postgres` job. It is removed together with the job, so run it while your
director is still on a bosh release that ships it. Do **not** upgrade to a bosh
release without the `postgres` job before you have migrated.

- On the bosh `postgres` job without the script: first upgrade to a bosh release
  that has both the job and the script.
- On the `postgres-13` job or with data in `/var/vcap/store/postgres-13`: first
  deploy such a release with the `postgres` job. It runs `pg_upgrade` to
  PostgreSQL 15. postgres-release 57.1.3 does not ship PostgreSQL 13.

With `databases.version: 15`, the postgres-release you deploy must ship the same
or a newer 15.x than the last bosh release you ran. Otherwise it refuses the
deploy as a downgrade. A newer major version does not have this restriction.

## Migrating

Take a backup first (for example with BBR). Then:

1. On the director VM, run:

   ```shell
   sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release
   ```

   It stops all processes and moves the data to where postgres-release expects
   it. The processes stay stopped.

2. Right away, deploy the director with the postgres-release job instead of the
   bosh `postgres` job, e.g. with an ops file like this:

   ```yaml
   - type: replace
     path: /instance_groups/name=bosh/jobs/name=postgres
     value:
       name: postgres
       release: postgres
       properties:
         databases:
           version: 15
           port: 5432
           databases:
           - name: bosh
           roles:
           - name: postgres
             password: ((postgres_password))

   - type: replace
     path: /releases/-
     value:
       name: postgres
       version: "57.1.3"
       url: https://bosh.io/d/github.com/cloudfoundry/postgres-release?v=57.1.3
       sha1: sha256:597269299a0c684043a104c3bd6f4b1e4388783f6ad730bc010736b339c35cbc
   ```

   Add every database from `postgres.additional_databases` (e.g. `uaa`,
   `credhub`) to `databases.databases`, and use the role and password the
   director connects with (`postgres.user` / `postgres.password`).

   Keep the database settings of the director and the other jobs (e.g.
   `director.db`) as they are. If your manifest defines them as a YAML anchor on
   the `postgres` properties, keep that block too.

`databases.version: 15` is the smallest step. With 16, 17 or 18,
postgres-release runs `pg_upgrade` during the deploy. You can also raise the
version in a later deploy.

## Property mapping

| Old (`bosh` release)            | New (`postgres-release`)                       |
|---------------------------------|------------------------------------------------|
| `postgres.user`                 | `databases.roles[].name`                       |
| `postgres.password`             | `databases.roles[].password`                   |
| `postgres.database`             | an entry in `databases.databases`              |
| `postgres.additional_databases` | further entries in `databases.databases`       |
| `postgres.port`                 | `databases.port` (default `5432`)              |
| `postgres.max_connections`      | `databases.max_connections` (default `500`, was `200`) |
| `postgres.listen_address`       | no equivalent, see below                       |

postgres-release always listens on all interfaces, while the bosh job listened
on `127.0.0.1` by default. Make sure port 5432 of the director is not reachable
from outside.

## Reindexing after stemcell upgrades

The bosh `postgres` job reindexed all databases when the glibc version of the
stemcell changed. postgres-release 57.1.3 does not do this. A newer glibc can
change how text is sorted, which leaves indexes on text columns inconsistent.
After a stemcell upgrade that changes glibc, including one made in the deploy
that switches to postgres-release, run on the director VM (with the package
directory of your `databases.version`):

```shell
PG=/var/vcap/packages/postgres-15
sudo LD_LIBRARY_PATH=$PG/lib $PG/bin/reindexdb --all -h 127.0.0.1 -p 5432 -U vcap
```

Then run `ALTER DATABASE <name> REFRESH COLLATION VERSION` for each database.

## Rolling back

Both ways back need the previous bosh release, the one that still ships the
`postgres` job.

### postgres-release has not started the database

This includes most failed deploys. Deploy the previous bosh release with the
bosh `postgres` job again. Its pre-start fails on purpose, because the data was
moved, but it puts the script back on the VM. Then run:

```shell
sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release --rollback
```

and repeat that deploy.

### postgres-release has started the database

`--rollback` then refuses to run. This also applies if a major upgrade got far
enough to start the old database. Restore the backup instead:

1. On the director VM, move the postgres-release data out of the way:

   ```shell
   sudo /var/vcap/bosh/bin/monit stop all
   sudo mv /var/vcap/store/postgres /var/vcap/store/postgres-release-discarded
   ```

2. Deploy the previous bosh release with the bosh `postgres` job. It creates an
   empty database.
3. Restore the backup, then delete
   `/var/vcap/store/postgres-release-discarded`.
