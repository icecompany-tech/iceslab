package parity_test

import (
	"context"
	"net"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// t2712RestoreCopy restores the synthetic fixture into one of two empty
// databases created by the isolated runner. The caller owns the returned pool.
func t2712RestoreCopy(t *testing.T, f productAccessOperator, database string) *pgxpool.Pool {
	t.Helper()
	if t.Name() != "TestE4MigrationHWIDRestorePostgres" || os.Getenv("ICESLAB_T27_HWID_RESTORE") != "1" ||
		runtime.GOOS != "linux" || os.Getuid() <= 0 || os.Geteuid() <= 0 {
		t.Fatal("HWID restore requires the opted-in non-root Linux fixture")
	}
	if database != "iceslab_t27_before" && database != "iceslab_t27_after" {
		t.Fatal("invalid HWID restore target")
	}
	parent := os.Getenv("ICESLAB_T27_PARENT_NET")
	current, nsErr := os.Readlink("/proc/self/ns/net")
	nsShape := regexp.MustCompile(`^net:\[[0-9]+\]$`)
	links, linkErr := net.Interfaces()
	if nsErr != nil || !nsShape.MatchString(parent) || !nsShape.MatchString(current) || current == parent ||
		linkErr != nil || len(links) != 1 || links[0].Name != "lo" ||
		links[0].Flags&(net.FlagLoopback|net.FlagUp) != net.FlagLoopback|net.FlagUp {
		t.Fatal("HWID restore requires a private loopback-only network namespace")
	}
	addrs, err := links[0].Addrs()
	if err != nil || len(addrs) == 0 {
		t.Fatal("cannot verify isolated loopback addresses")
	}
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err != nil || !ip.IsLoopback() {
			t.Fatal("unexpected address in HWID restore namespace")
		}
	}

	const host, source = "127.0.0.1", "iceslab_product_access_test"
	portText := os.Getenv("PGPORT")
	port, portErr := strconv.ParseUint(portText, 10, 16)
	dsn, dsnErr := url.Parse(os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL"))
	if os.Getenv("PGHOST") != host || portErr != nil || port == 0 || strconv.FormatUint(port, 10) != portText ||
		dsnErr != nil || (dsn.Scheme != "postgres" && dsn.Scheme != "postgresql") || dsn.User != nil ||
		dsn.Host != net.JoinHostPort(host, portText) || dsn.EscapedPath() != "/"+source ||
		dsn.ForceQuery || dsn.RawQuery != "" || dsn.Fragment != "" || f.pool == nil || f.ctx == nil {
		t.Fatal("invalid HWID restore fixture endpoint")
	}
	cfg := f.pool.Config()
	user, password := os.Getenv("PGUSER"), os.Getenv("PGPASSWORD")
	conn := cfg.ConnConfig
	if user == "" || conn.User != user || conn.Password != password || conn.Host != host ||
		conn.Port != uint16(port) || conn.Database != source || conn.TLSConfig != nil || len(conn.Fallbacks) != 0 {
		t.Fatal("HWID restore fixture connection differs from its runner")
	}

	ctx, cancel := context.WithTimeout(f.ctx, 40*time.Second)
	defer cancel()
	server := func(pool *pgxpool.Pool, db string) time.Time {
		t.Helper()
		var valid bool
		var start time.Time
		err := pool.QueryRow(ctx, `SELECT COALESCE(current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
			AND inet_client_addr()='127.0.0.1'::inet AND inet_server_port()=$2 AND current_user=$3
			AND current_setting('server_version_num')::int / 10000 = 16, false), pg_postmaster_start_time()`,
			db, int(port), user).Scan(&valid, &start)
		if err != nil || !valid || start.IsZero() {
			t.Fatal("could not verify the isolated PostgreSQL 16 endpoint")
		}
		return start
	}
	sourceStart := server(f.pool, source)
	var initialized bool
	if err := f.pool.QueryRow(ctx, `SELECT to_regclass('public.users') IS NOT NULL
		AND to_regclass('public.hwid_user_devices') IS NOT NULL AND to_regnamespace('panel') IS NOT NULL`).Scan(&initialized); err != nil || !initialized {
		t.Fatal("HWID restore source is missing fixture schema")
	}

	conn.Database = database
	copyPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("could not open the isolated restore target")
	}
	success := false
	defer func() {
		if !success {
			copyPool.Close()
		}
	}()
	checkEmpty := func() {
		t.Helper()
		if !server(copyPool, database).Equal(sourceStart) {
			t.Fatal("HWID restore target is on a different PostgreSQL instance")
		}
		var empty bool
		err := copyPool.QueryRow(ctx, `SELECT to_regnamespace('public') IS NOT NULL
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_namespace
				WHERE nspname NOT IN ('public','pg_catalog','pg_toast','information_schema'))
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend
				WHERE refclassid='pg_catalog.pg_namespace'::regclass AND refobjid=to_regnamespace('public'))
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_extension WHERE extname <> 'plpgsql')
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_largeobject_metadata)
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_event_trigger)
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_foreign_server)
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_foreign_data_wrapper)
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_publication)
			AND NOT EXISTS (SELECT FROM pg_catalog.pg_subscription WHERE subdbid =
				(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database()))`).Scan(&empty)
		if err != nil || !empty {
			t.Fatal("refusing to restore over a nonempty or unverifiable target")
		}
	}
	checkEmpty()

	dir := t.TempDir()
	archive, err := os.CreateTemp(dir, "hwid-*.dump") // Created with mode 0600.
	if err != nil {
		t.Fatal("could not create a private HWID fixture archive")
	}
	defer func() {
		_ = archive.Close()
		if err := os.Remove(archive.Name()); err != nil {
			t.Error("could not remove private HWID fixture archive")
		}
	}()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LC_ALL=C",
		"PGUSER=" + user, "PGSSLMODE=disable", "PGPASSFILE=/dev/null"}
	if password != "" {
		env = append(env, "PGPASSWORD="+password)
	}
	command := func(tool, db string, args ...string) *exec.Cmd {
		// Debian's wrapper can select a newer client even for a PG16 server.
		path := "/usr/lib/postgresql/16/bin/" + tool
		if _, err := os.Stat(path); os.IsNotExist(err) {
			path = tool
		}
		version := exec.CommandContext(ctx, path, "--version")
		version.Env = env
		version.WaitDelay = 2 * time.Second
		out, err := version.Output()
		if err != nil || !strings.HasPrefix(string(out), tool+" (PostgreSQL) 16.") {
			t.Fatal("PostgreSQL 16 fixture client is unavailable")
		}
		cmd := exec.CommandContext(ctx, path, append([]string{
			"--host", host, "--port", portText, "--dbname", db, "--no-password",
		}, args...)...)
		cmd.Env = env
		cmd.WaitDelay = 2 * time.Second
		return cmd
	}
	dump := command("pg_dump", source, "-Fc")
	dump.Stdout = archive
	if err := dump.Run(); err != nil {
		t.Fatal("could not dump the isolated HWID fixture")
	}
	if _, err := archive.Seek(0, 0); err != nil {
		t.Fatal("could not rewind the private HWID fixture archive")
	}
	// The dump can take time. Recheck the target immediately before writing.
	checkEmpty()
	restore := command("pg_restore", database, "--exit-on-error", "--single-transaction", "--no-owner", "--no-privileges")
	restore.Stdin = archive
	if err := restore.Run(); err != nil {
		t.Fatal("could not restore the isolated HWID fixture")
	}
	if !server(copyPool, database).Equal(sourceStart) {
		t.Fatal("HWID restore target changed PostgreSQL instance")
	}
	var restored bool
	if err := copyPool.QueryRow(ctx, "SELECT to_regclass('public.hwid_user_devices') IS NOT NULL").Scan(&restored); err != nil || !restored {
		t.Fatal("restored HWID fixture is missing the device relation")
	}
	success = true
	return copyPool
}
