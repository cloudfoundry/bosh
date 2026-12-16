# Upgrading from jobs/postgres-13

The `postgres-13` job and package have been removed from the bosh release. The
`postgres` job (PostgreSQL 15) replaces them.

## Upgrade in two steps

This release cannot upgrade PostgreSQL 13 data. If your director still has its
data in `/var/vcap/store/postgres-13`, upgrade with an earlier release first:

1. Deploy bosh release 284.0.2 with the `postgres` job instead of
   `postgres-13`:

   ```yaml
   instance_groups:
   - name: bosh
     jobs:
     - name: postgres    # was: postgres-13
       release: bosh
   ```

   No property changes are needed, both jobs share the same `postgres.*`
   properties. The job detects `/var/vcap/store/postgres-13` and runs
   `pg_upgrade` to PostgreSQL 15.

2. Upgrade to this release.

If you skip the first step, the `postgres` job's pre-start fails and names the
release to use. It does not create an empty database, and it does not delete the
PostgreSQL 13 data.

# Moving to cloudfoundry/postgres-release

The director database will move from the postgres jobs in this release to
[cloudfoundry/postgres-release](https://github.com/cloudfoundry/postgres-release).
postgres-release runs alongside the existing jobs for a while, and the switch
happens only once it's proven to work.

The steps, each in its own PR:

1. Add BRATS tests that deploy postgres-release with PostgreSQL 15 to 18
   (`brats-postgres-15` to `brats-postgres-18`). They run in CI but don't
   block `delivery`. Nothing changes for operators.
2. Add the `brats-postgres-*` jobs to `delivery` once they're stable, and
   deprecate the `postgres` job.
3. Remove the `postgres-13` job and package (done).
4. Switch the director to postgres-release and remove the old postgres jobs
   and packages.

Until step 4, keep using the `postgres` job from this release.
