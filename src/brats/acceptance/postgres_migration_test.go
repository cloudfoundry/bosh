package acceptance_test

import (
	"fmt"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gexec"

	"brats/utils"
)

var _ = Describe("migration from the bosh postgres job to postgres-release", Label("postgres-release"), func() {
	const (
		deployTimeout = 20 * time.Minute
		sshTimeout    = 5 * time.Minute
		marker        = "brats_migration_marker"
	)

	var pgVersion int

	BeforeEach(func() {
		var err error
		pgVersion, err = strconv.Atoi(utils.LoadEnvOrDefault("PG_VERSION", strconv.Itoa(defaultPGVersion)))
		Expect(err).NotTo(HaveOccurred(), "PG_VERSION must be an integer")
		Expect(supportedPGVersions).To(ContainElement(pgVersion), "PG_VERSION must be one of %v", supportedPGVersions)
	})

	ssh := func(deploymentName, command string) string {
		session := utils.OuterBosh("-d", deploymentName, "ssh", "bosh/0", "-c", command)
		Eventually(session, sshTimeout).Should(gexec.Exit(0))
		return string(session.Out.Contents())
	}

	psqlCommand := func(pkg, sql string) string {
		return fmt.Sprintf(
			`sudo LD_LIBRARY_PATH=/var/vcap/packages/%[1]s/lib /var/vcap/packages/%[1]s/bin/psql -h 127.0.0.1 -p 5432 -U vcap -d bosh -tAc "%[2]s"`,
			pkg, sql,
		)
	}

	psql := func(deploymentName, pkg, sql string) string {
		return ssh(deploymentName, psqlCommand(pkg, sql))
	}

	// The bosh job starts PostgreSQL before it creates the database, and on a
	// fresh cluster create-database waits about 30s before it does so.
	eventuallyPsql := func(deploymentName, pkg, sql string) string {
		var output string
		Eventually(func(g Gomega) {
			session := utils.OuterBosh("-d", deploymentName, "ssh", "bosh/0", "-c", psqlCommand(pkg, sql))
			g.Eventually(session, sshTimeout).Should(gexec.Exit(0))
			output = string(session.Out.Contents())
		}, sshTimeout, 10*time.Second).Should(Succeed())
		return output
	}

	deployBoshPostgresJobWithMarker := func(deploymentName string) {
		DeferCleanup(func() {
			if utils.SkipCleanup() {
				return
			}
			session := utils.OuterBosh("-n", "delete-deployment", "-d", deploymentName, "--force")
			Eventually(session, 10*time.Minute).Should(gexec.Exit(0))
		})

		By("deploying the bosh release's postgres job")
		session := utils.OuterBosh("deploy", "-n", utils.AssetPath("postgres-manifest.yml"),
			"-d", deploymentName,
			"-v", fmt.Sprintf("stemcell-os=%s", utils.StemcellOS()),
			"-v", fmt.Sprintf("deployment-name=%s", deploymentName),
		)
		Eventually(session, deployTimeout).Should(gexec.Exit(0))

		By("writing a marker row")
		eventuallyPsql(deploymentName, "postgres-15", fmt.Sprintf("CREATE TABLE %[1]s (v text); INSERT INTO %[1]s VALUES ('migrated')", marker))
	}

	It("moves the data with migrate-to-postgres-release and keeps it", func() {
		deploymentName := fmt.Sprintf("postgres-migration-%d-%x", pgVersion, GinkgoT().RandomSeed())
		deployBoshPostgresJobWithMarker(deploymentName)

		By("running migrate-to-postgres-release")
		Expect(ssh(deploymentName, "sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release")).To(ContainSubstring("Done."))

		By(fmt.Sprintf("deploying postgres-release with PostgreSQL %d on the same instance group", pgVersion))
		session := utils.OuterBosh("deploy", "-n", utils.AssetPath("postgres-release-manifest.yml"),
			"-o", utils.AssetPath("op-postgres-release-on-bosh-instance-group.yml"),
			"-d", deploymentName,
			"-v", fmt.Sprintf("stemcell-os=%s", utils.StemcellOS()),
			"-v", fmt.Sprintf("deployment-name=%s", deploymentName),
			"-v", fmt.Sprintf("pg-version=%d", pgVersion),
		)
		Eventually(session, deployTimeout).Should(gexec.Exit(0))

		pkg := fmt.Sprintf("postgres-%d", pgVersion)
		By("checking the running major version")
		Expect(psql(deploymentName, pkg,
			"SELECT 'pgmajor=' || current_setting('server_version_num')::int / 10000",
		)).To(ContainSubstring(fmt.Sprintf("pgmajor=%d", pgVersion)))

		By("checking that the marker row survived the migration")
		Expect(psql(deploymentName, pkg, fmt.Sprintf("SELECT 'marker=' || v FROM %s", marker))).To(ContainSubstring("marker=migrated"))
	})

	It("moves the data back with --rollback and keeps it", func() {
		if pgVersion != defaultPGVersion {
			Skip(fmt.Sprintf("the rollback does not involve postgres-release; it runs with PG_VERSION=%d only", defaultPGVersion))
		}

		deploymentName := fmt.Sprintf("postgres-rollback-%x", GinkgoT().RandomSeed())
		deployBoshPostgresJobWithMarker(deploymentName)

		By("running migrate-to-postgres-release")
		Expect(ssh(deploymentName, "sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release")).To(ContainSubstring("Done."))

		By("running migrate-to-postgres-release --rollback")
		Expect(ssh(deploymentName, "sudo /var/vcap/jobs/postgres/bin/migrate-to-postgres-release --rollback")).To(ContainSubstring("Done."))

		By("checking that the data is back and nothing is left of the migration")
		Expect(ssh(deploymentName,
			"sudo test -f /var/vcap/store/postgres-15/PG_VERSION && sudo test ! -e /var/vcap/store/postgres && echo rolled-back",
		)).To(ContainSubstring("rolled-back"))

		By("starting the processes again")
		ssh(deploymentName, "sudo /var/vcap/bosh/bin/monit start all")

		By("checking that the marker row survived the rollback")
		// monit starts the processes in the background, so the database is not up right away.
		Expect(eventuallyPsql(deploymentName, "postgres-15",
			fmt.Sprintf("SELECT 'marker=' || v FROM %s", marker),
		)).To(ContainSubstring("marker=migrated"))
	})
})
