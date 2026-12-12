# Migrating the director database to cloudfoundry/postgres-release

## Migrating is optional for now

You do not have to migrate yet. The bosh `postgres` job still works as before,
and upgrading the bosh release does not move or change any data on its own.
The only difference is a deprecation warning. Migrate when it suits you.

It becomes required with the release that removes the `postgres` job (step 4
of the rollout below). The migration script is removed together with the job,
so migrate before you upgrade to that release.

## Deprecation notice

Both PostgreSQL jobs shipped inside the bosh release are **deprecated**:

| Job           | PostgreSQL | Status     |
|---------------|------------|------------|
| `postgres-13` | 13         | deprecated |
| `postgres`    | 15         | deprecated |

Their replacement is the `postgres` job from
[cloudfoundry/postgres-release](https://github.com/cloudfoundry/postgres-release).
The `postgres-13` job is removed first, in its own change. The `postgres` job
and the `postgres-15` and `postgres-13` packages are removed in the same change
that switches the director to postgres-release. There is no further
transition period.

Directors still on `postgres-13` first move to the bosh `postgres` job: replace
the `postgres-13` job with `postgres` in the director manifest. No property
changes are needed. On the first deploy it finds `/var/vcap/store/postgres-13`
and runs `pg_upgrade` to PostgreSQL 15. From there, migrate to postgres-release
as described below. Do not switch from `postgres-13` to postgres-release
directly, it would start with an empty database.

## Rollout of cloudfoundry/postgres-release

1. **Parallel validation (done).** CI runs the `brats-postgres-15/16/17/18`
   jobs against postgres-release: a fresh deploy, an upgrade from the previous
   major version, and a migration from the bosh `postgres` job. PostgreSQL 15
   is the default, and its job also tests rolling the migration back. The regular BRATS jobs exclude them
   (`LABEL_FILTER: "!postgres-release"`).
2. **Gating (current).** The `brats-postgres-*` jobs are in the `passed:`
   list of `delivery`, so no bosh release ships unless it works with
   postgres-release. The `postgres` job is deprecated.
3. **Remove `postgres-13`.** Delete `jobs/postgres-13`. Keep
   `packages/postgres-13`, the `postgres` job needs it to upgrade from
   PostgreSQL 13.
4. **Switch and drop.** Point the director at postgres-release (for example in
   bosh-deployment). In the same change, delete `jobs/postgres`,
   `packages/postgres-15` and `packages/postgres-13`, along with their CI jobs
   and images.

## Migrating an existing director

This is optional for now, see above.

The bosh `postgres` job keeps its data in `/var/vcap/store/postgres-15`.
postgres-release expects it in `/var/vcap/store/postgres/postgres-<version>`,
next to a `POSTGRES_DATA_VERSION` file. Without that file, postgres-release
creates a new, empty database. So swapping the job alone is **not** enough.

The bosh `postgres` job ships `bin/migrate-to-postgres-release` for this. It
stops all processes on the VM, checks that PostgreSQL was shut down cleanly
and moves the data into the postgres-release layout. It is a rename on the
same disk, so it is quick and needs no extra space. It also removes the
`data_directory` line from the moved `postgresql.conf`, which would otherwise
still point to the old location.

This bosh release and postgres-release 57.1.3 both ship PostgreSQL 15.20, so
postgres-release takes the data over as it is. With `databases.version: 15`, the
postgres-release you deploy must ship the same or a newer 15.x than your bosh
release. Otherwise it refuses the deploy as a downgrade. A newer major version
does not have this restriction.

Take a backup first (for example with BBR). Then:

1. Make sure the director runs the bosh `postgres` job of a bosh release that
   ships the script.
2. On the director VM, run:

   ```shell
   sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release
   ```

   All processes stay stopped afterwards.
3. Right away, deploy the director with the postgres-release job instead of
   the bosh `postgres` job, e.g. with an ops file like this:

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
   `credhub`) to `databases.databases`, and keep the role and password the
   director uses (`postgres.user` / `postgres.password`).

   `databases.version: 15` is the smallest step. A newer version also works:
   postgres-release then runs `pg_upgrade` during the deploy. A major upgrade,
   or a newer 15.x, copies the data and keeps the old copy until the next
   upgrade, so make sure the persistent disk has room for a second copy of the
   database.

Note that postgres-release listens on all interfaces, while the bosh job
listened on `127.0.0.1` by default. Make sure port 5432 of the director is not
reachable from outside.

### Reindexing after stemcell upgrades

The bosh `postgres` job reindexes all databases when the glibc version of the
stemcell changes. postgres-release 57.1.3 does not do this. A newer glibc can
change how text is sorted, which leaves indexes on text columns inconsistent.
After a stemcell upgrade that changes glibc, including one made in the deploy
that switches to postgres-release, run on the director VM (with the package
directory of your `databases.version`):

```shell
PG=/var/vcap/packages/postgres-15
sudo LD_LIBRARY_PATH=$PG/lib $PG/bin/reindexdb --all -h 127.0.0.1 -p 5432 -U vcap
```

Then run `ALTER DATABASE <name> REFRESH COLLATION VERSION` for each database.

### Rolling back

Until postgres-release has started the database, the move can be undone. The
script stops all processes first:

```shell
sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release --rollback
sudo /var/vcap/bosh/bin/monit start all
```

If you have already tried to deploy postgres-release and the deploy failed, the
script is no longer on the VM, because the job from postgres-release replaced
the bosh job. Deploy the bosh `postgres` job again first. Its pre-start fails on
purpose, but it puts the script back. Then run `--rollback` and repeat the
deploy. Do not run `monit start all` while postgres-release is still installed.

Files that the failed deploy left in `/var/vcap/store/postgres` are moved to
`/var/vcap/store/postgres-release-leftovers.<timestamp>`.

If the bosh `postgres` job is deployed again while the data is moved, its
pre-start fails instead of creating an empty database, and asks for either the
postgres-release deploy or the rollback.

If the migration script was interrupted, run it again to finish the move, or
run it with `--rollback` to undo it.

#### After postgres-release has started the database

The script records the latest checkpoint location of the database when it
moves the data. PostgreSQL writes a new checkpoint whenever it shuts down, so
once postgres-release has started the database, `--rollback` refuses to run,
even if postgres-release uses the same PostgreSQL version. The same applies if
a major upgrade got far enough to start the old database. Go back by restoring
the backup instead:

1. On the director VM, move the postgres-release data out of the way:

   ```shell
   sudo /var/vcap/bosh/bin/monit stop all
   sudo mv /var/vcap/store/postgres /var/vcap/store/postgres-release-discarded
   ```

2. Deploy the director with the bosh `postgres` job again. It creates an empty
   database.
3. Restore the backup, then delete
   `/var/vcap/store/postgres-release-discarded`.
