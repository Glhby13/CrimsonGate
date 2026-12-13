//go:build integration

package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Glhby13/CrimsonGate/pkg/models"
	"github.com/grafana/grafana-plugin-sdk-go/backend"
	goora "github.com/sijms/go-ora/v2"
)

func selectResilienceTarget(t *testing.T) integrationTarget {
	t.Helper()
	targets := loadIntegrationTargets(os.Getenv)
	if err := validateIntegrationTargets(targets); err != nil {
		t.Fatal(err)
	}
	var fallback *integrationTarget
	for i := range targets {
		tgt := &targets[i]
		if !tgt.Configured {
			continue
		}
		if tgt.ConfigErr != nil {
			t.Fatalf("invalid %s configuration: %s", tgt.Slot, redactSensitiveText(tgt.ConfigErr.Error(), tgt.Settings, tgt.RawDSN))
		}
		if tgt.Slot == "26ai" {
			return *tgt
		}
		if fallback == nil {
			fallback = tgt
		}
	}
	if fallback != nil {
		return *fallback
	}
	t.Skip("no CG_IT_<VER>_* target configured for resilience integration tests")
	return integrationTarget{}
}

func newResilienceDatasource(t *testing.T, s *models.PluginSettings) *Datasource {
	t.Helper()
	jsonData, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal plugin settings: %v", err)
	}
	inst, err := NewDatasource(context.Background(), backend.DataSourceInstanceSettings{
		JSONData: jsonData,
		DecryptedSecureJSONData: map[string]string{
			"password":       s.Secrets.Password,
			"walletPassword": s.Secrets.WalletPassword,
			"tlsCACert":      s.Secrets.TLSCACert,
			"tlsClientCert":  s.Secrets.TLSClientCert,
			"tlsClientKey":   s.Secrets.TLSClientKey,
		},
	})
	if err != nil {
		t.Fatalf("NewDatasource failed: %s", redactSensitiveText(err.Error(), s))
	}
	ds, ok := inst.(*Datasource)
	if !ok {
		t.Fatalf("unexpected instance type %T", inst)
	}
	t.Cleanup(ds.Dispose)
	return ds
}

func assertSanitizedMessage(t *testing.T, msg string, s *models.PluginSettings, extraForbidden ...string) {
	t.Helper()
	lower := strings.ToLower(msg)
	forbidden := []string{"oracle://"}
	if s != nil {
		forbidden = append(forbidden, s.Secrets.Password, s.Secrets.WalletPassword, s.User, s.Host, s.ServiceName, strconv.Itoa(s.Port))
	}
	forbidden = append(forbidden, extraForbidden...)
	for _, tok := range forbidden {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(tok)) {
			t.Fatalf("sanitized error message leaked sensitive/internal detail (msg=%q)", redactSensitiveText(msg, s))
		}
	}
}

func resolveCrimsonGateOracleContainer(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not available")
	}
	if explicit := strings.TrimSpace(os.Getenv("CG_IT_ORACLE_CONTAINER")); explicit != "" {
		if !strings.HasPrefix(explicit, "crimsongate-oracle-") {
			t.Fatalf("refusing to manipulate non-crimsongate container %q", explicit)
		}
		return explicit
	}
	out, err := exec.Command("docker", "ps", "--format", "{{.Names}}", "--filter", "name=^crimsongate-oracle-").Output()
	if err != nil {
		t.Skipf("unable to query docker containers: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		name := strings.TrimSpace(line)
		if strings.HasPrefix(name, "crimsongate-oracle-") {
			return name
		}
	}
	t.Skip("no running crimsongate-oracle-* container found")
	return ""
}

func runDockerContainerCmd(t *testing.T, container string, args ...string) string {
	t.Helper()
	if !strings.HasPrefix(container, "crimsongate-oracle-") {
		t.Fatalf("refusing to run docker %v on non-crimsongate container %q", args, container)
	}
	fullArgs := append(args, container)
	cmd := exec.Command("docker", fullArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v %s failed: %v (%s)", args, container, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

func containerHealthStatus(container string) (string, error) {
	out, err := exec.Command("docker", "inspect", "-f", "{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{end}}", container).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func waitContainerHealthy(t *testing.T, container string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, err := containerHealthStatus(container)
		if err == nil && (status == "running|healthy" || status == "running|") {
			return
		}
		time.Sleep(1 * time.Second)
	}
	status, _ := containerHealthStatus(container)
	t.Fatalf("container %s did not become healthy within %s (last=%q)", container, timeout, status)
}

func querySessionSID(t *testing.T, ctx context.Context, d *Datasource) string {
	t.Helper()
	resp := runQueryJSON(ctx, d, "SID", "SELECT SYS_CONTEXT('USERENV','SID') || ',' || SYS_CONTEXT('USERENV','SESSIONID') FROM dual", "table")
	if resp.Error != nil || len(resp.Frames) != 1 || resp.Frames[0].Rows() != 1 {
		t.Fatalf("SID query failed: %v", resp.Error)
	}
	v, ok := resp.Frames[0].Fields[0].At(0).(*string)
	if !ok || v == nil || *v == "" {
		t.Fatal("unexpected empty SID")
	}
	return *v
}

// TestOracleResilience verifies Fase 3 connection resilience and sanitized error
// messages against a live Oracle 26ai (or configured matrix) database.
func TestOracleResilience(t *testing.T) {
	tgt := selectResilienceTarget(t)
	base := clonePluginSettings(tgt.Settings)
	base.QueryTimeoutSeconds = 10
	base.MaxOpenConns = 2
	base.MaxIdleConns = 2
	base.ConnMaxLifetimeSeconds = 300

	// (a) Wrong password -> clear error, no DSN/password/host internals leaked.
	t.Run("WrongPassword", func(t *testing.T) {
		bad := clonePluginSettings(base)
		bad.Secrets.Password = "WrongPassSentinel#98765"
		bad.QueryTimeoutSeconds = 10
		ds := newResilienceDatasource(t, bad)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		hr, err := ds.CheckHealth(ctx, &backend.CheckHealthRequest{})
		if err != nil {
			t.Fatalf("CheckHealth returned Go error: %v", err)
		}
		if hr.Status != backend.HealthStatusError {
			t.Fatalf("expected HealthStatusError for wrong password, got %v (%q)", hr.Status, hr.Message)
		}
		if !strings.Contains(hr.Message, "ORA-01017") || !strings.Contains(strings.ToLower(hr.Message), "authentication failed") {
			t.Fatalf("unexpected CheckHealth message for wrong password: %q", hr.Message)
		}
		assertSanitizedMessage(t, hr.Message, bad)

		qr := runQueryJSON(ctx, ds, "AUTH", "SELECT 1 FROM dual", "table")
		if qr.Error == nil {
			t.Fatal("expected QueryData to fail with wrong password")
		}
		if !strings.Contains(qr.Error.Error(), "ORA-01017") || !strings.Contains(strings.ToLower(qr.Error.Error()), "authentication failed") {
			t.Fatalf("unexpected QueryData error for wrong password: %q", qr.Error.Error())
		}
		assertSanitizedMessage(t, qr.Error.Error(), bad)
	})

	// (b) DB container stopped then restarted -> next query/health check recovers without plugin restart.
	t.Run("ContainerStopRestartRecovery", func(t *testing.T) {
		container := resolveCrimsonGateOracleContainer(t)
		t.Cleanup(func() {
			status, err := containerHealthStatus(container)
			if err != nil || !strings.HasPrefix(status, "running|healthy") {
				_ = exec.Command("docker", "start", container).Run()
				deadline := time.Now().Add(2 * time.Minute)
				for time.Now().Before(deadline) {
					if st, e := containerHealthStatus(container); e == nil && st == "running|healthy" {
						break
					}
					time.Sleep(1 * time.Second)
				}
			}
		})

		s := clonePluginSettings(base)
		s.MaxOpenConns = 2
		s.MaxIdleConns = 2
		s.ConnMaxLifetimeSeconds = 300
		s.QueryTimeoutSeconds = 10
		ds := newResilienceDatasource(t, s)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()

		// Warm pool and confirm initial healthy state.
		hr, err := ds.CheckHealth(ctx, &backend.CheckHealthRequest{})
		if err != nil || hr.Status != backend.HealthStatusOk {
			t.Fatalf("initial CheckHealth failed: status=%v msg=%q err=%v", hr.Status, hr.Message, err)
		}
		sid1 := querySessionSID(t, ctx, ds)

		// Phase 1: stop container -> verify error while down -> start -> recover on SAME Datasource.
		runDockerContainerCmd(t, container, "stop")

		downCtx, downCancel := context.WithTimeout(ctx, 10*time.Second)
		hrDown, err := ds.CheckHealth(downCtx, &backend.CheckHealthRequest{})
		downCancel()
		if err != nil {
			t.Fatalf("CheckHealth while DB stopped returned Go error: %v", err)
		}
		if hrDown.Status != backend.HealthStatusError {
			t.Fatalf("expected HealthStatusError while container stopped, got %v (%q)", hrDown.Status, hrDown.Message)
		}
		assertSanitizedMessage(t, hrDown.Message, s)

		runDockerContainerCmd(t, container, "start")
		waitContainerHealthy(t, container, 2*time.Minute)

		hrUp, err := ds.CheckHealth(ctx, &backend.CheckHealthRequest{})
		if err != nil || hrUp.Status != backend.HealthStatusOk {
			t.Fatalf("CheckHealth did not recover after restart: status=%v msg=%q err=%v", hrUp.Status, hrUp.Message, err)
		}
		sid2 := querySessionSID(t, ctx, ds)
		if sid2 == sid1 {
			t.Logf("note: Oracle reused identical SID/SESSIONID tuple after restart (%s)", sid2)
		}

		// Phase 2: idle connection sitting in pool across stop+start without any query while stopped.
		// The VERY FIRST QueryData call after restart must discard the stale conn and succeed.
		runDockerContainerCmd(t, container, "stop")
		runDockerContainerCmd(t, container, "start")
		waitContainerHealthy(t, container, 2*time.Minute)

		recResp := runQueryJSON(ctx, ds, "IDLE_REC", "SELECT 1 AS ok FROM dual", "table")
		if recResp.Error != nil || len(recResp.Frames) != 1 || recResp.Frames[0].Rows() != 1 {
			t.Fatalf("first query after idle stop/start did not recover: err=%v", recResp.Error)
		}
		hrRec, err := ds.CheckHealth(ctx, &backend.CheckHealthRequest{})
		if err != nil || hrRec.Status != backend.HealthStatusOk {
			t.Fatalf("CheckHealth after idle stop/start failed: status=%v msg=%q err=%v", hrRec.Status, hrRec.Message, err)
		}
	})

	// (c) docker pause during a running query -> fails within query timeout, no hang; pool recovers after unpause.
	t.Run("PauseDuringRunningQuery", func(t *testing.T) {
		container := resolveCrimsonGateOracleContainer(t)
		t.Cleanup(func() {
			_ = exec.Command("docker", "unpause", container).Run()
		})

		s := clonePluginSettings(base)
		s.QueryTimeoutSeconds = 3
		s.MaxOpenConns = 2
		s.MaxIdleConns = 1
		ds := newResilienceDatasource(t, s)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		// Warm connection and check whether CG_METRICS.SLOW_QUERY is available.
		slowSQL := `SELECT SUM(SQRT(a.id + b.id + c.id + d.id)) AS work_units
			FROM (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) a
			CROSS JOIN (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) b
			CROSS JOIN (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) c
			CROSS JOIN (SELECT LEVEL id FROM dual CONNECT BY LEVEL <= 150) d`
		if hasTableVisible(t, ctx, ds.db, "CG_METRICS", "SLOW_QUERY") {
			slowSQL = "SELECT * FROM CG_METRICS.SLOW_QUERY"
		}

		resCh := make(chan backend.DataResponse, 1)
		started := time.Now()
		go func() {
			resCh <- runQueryJSON(ctx, ds, "PAUSE", slowSQL, "table")
		}()

		// Let the query enter execution on Oracle, then freeze the container.
		time.Sleep(350 * time.Millisecond)
		runDockerContainerCmd(t, container, "pause")

		var resp backend.DataResponse
		select {
		case resp = <-resCh:
		case <-time.After(12 * time.Second):
			_ = exec.Command("docker", "unpause", container).Run()
			t.Fatal("query hung past 12s while container was paused (QueryTimeoutSeconds=3)")
		}
		elapsed := time.Since(started)

		// Unpause before checking assertions so cleanup is immediate even on failure.
		runDockerContainerCmd(t, container, "unpause")

		if resp.Error == nil {
			t.Fatal("expected query to fail while container was paused")
		}
		if elapsed < 2*time.Second || elapsed > 8*time.Second {
			t.Fatalf("paused query elapsed %s, expected within 2s..8s (QueryTimeoutSeconds=3)", elapsed)
		}
		msg := strings.ToLower(resp.Error.Error())
		if !containsAny(msg, "timeout", "deadline exceeded", "connection lost", "ora-01013") {
			t.Fatalf("unexpected error for paused query: %q", resp.Error.Error())
		}
		assertSanitizedMessage(t, resp.Error.Error(), s)

		// Verify the same pool discarded the bad timed-out connection and recovers cleanly.
		waitContainerHealthy(t, container, 30*time.Second)
		rec := runQueryJSON(ctx, ds, "UNPAUSE_REC", "SELECT 1 AS ok FROM dual", "table")
		if rec.Error != nil || len(rec.Frames) != 1 || rec.Frames[0].Rows() != 1 {
			t.Fatalf("pool did not recover after unpause: %v", rec.Error)
		}
	})

	// (d) Pool exhaustion (MaxOpenConns=1, concurrent queries) -> clean wait and clean timeout.
	t.Run("PoolExhaustion", func(t *testing.T) {
		s := clonePluginSettings(base)
		s.MaxOpenConns = 1
		s.MaxIdleConns = 1
		s.QueryTimeoutSeconds = 10
		ds := newResilienceDatasource(t, s)

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		// Warm pool.
		if r := runQueryJSON(ctx, ds, "WARM", "SELECT 1 FROM dual", "table"); r.Error != nil {
			t.Fatalf("warmup query failed: %v", r.Error)
		}

		// Phase 1: hold the only connection briefly; concurrent waiters must queue cleanly and all succeed.
		holder, err := ds.db.Conn(ctx)
		if err != nil {
			t.Fatalf("acquire pool holder conn: %s", safeError(err))
		}
		const waiters = 3
		errs := make(chan error, waiters)
		var wg sync.WaitGroup
		for i := 0; i < waiters; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				r := runQueryJSON(ctx, ds, fmt.Sprintf("W%d", idx), "SELECT 1 AS ok FROM dual", "table")
				if r.Error != nil {
					errs <- r.Error
					return
				}
				if len(r.Frames) != 1 || r.Frames[0].Rows() != 1 {
					errs <- fmt.Errorf("waiter %d returned unexpected frame", idx)
				}
			}(i)
		}
		time.Sleep(350 * time.Millisecond)
		if err := holder.Close(); err != nil {
			t.Fatalf("release pool holder conn: %v", err)
		}
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Fatalf("queued waiter failed after pool slot released: %v", e)
		}

		// Phase 2: keep the sole connection occupied beyond caller's timeout -> clean timeout, no hang.
		holder2, err := ds.db.Conn(ctx)
		if err != nil {
			t.Fatalf("acquire second pool holder conn: %s", safeError(err))
		}
		defer func() { _ = holder2.Close() }()

		shortCtx, shortCancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer shortCancel()
		start := time.Now()
		toResp := runQueryJSON(shortCtx, ds, "EXHAUST", "SELECT 1 FROM dual", "table")
		elapsed := time.Since(start)
		if toResp.Error == nil {
			t.Fatal("expected timeout when pool is exhausted")
		}
		if elapsed < 400*time.Millisecond || elapsed > 3*time.Second {
			t.Fatalf("pool exhaustion timeout elapsed %s, expected 400ms..3s", elapsed)
		}
		if !strings.Contains(strings.ToLower(toResp.Error.Error()), "timeout") {
			t.Fatalf("expected clean timeout message on pool exhaustion, got %q", toResp.Error.Error())
		}
		assertSanitizedMessage(t, toResp.Error.Error(), s)

		// Release holder and confirm pool returns to normal immediately.
		if err := holder2.Close(); err != nil {
			t.Fatalf("release second pool holder conn: %v", err)
		}
		after := runQueryJSON(ctx, ds, "AFTER_EXHAUST", "SELECT 1 AS ok FROM dual", "table")
		if after.Error != nil || len(after.Frames) != 1 || after.Frames[0].Rows() != 1 {
			t.Fatalf("query after pool exhaustion recovery failed: %v", after.Error)
		}
	})

	// (e) Locked account (ORA-28000) and expired password (ORA-28001) mapped to friendly messages.
	t.Run("LockedAndExpiredAccounts", func(t *testing.T) {
		adminPass := strings.TrimSpace(os.Getenv("CG_IT_ADMIN_PASSWORD"))
		if adminPass == "" {
			if isTruthyEnv(os.Getenv("CG_IT_REQUIRE_RESILIENCE_ADMIN")) {
				t.Fatal("CG_IT_ADMIN_PASSWORD is required when CG_IT_REQUIRE_RESILIENCE_ADMIN=1")
			}
			t.Skip("CG_IT_ADMIN_PASSWORD unset; skipping locked/expired account test")
		}
		adminUser := firstNonEmptyStr(os.Getenv("CG_IT_ADMIN_USER"), "SYSTEM")

		adminURL := url.URL{
			Scheme: "oracle",
			User:   url.UserPassword(adminUser, adminPass),
			Host:   net.JoinHostPort(base.Host, strconv.Itoa(base.Port)),
			Path:   "/" + base.ServiceName,
		}
		q := url.Values{"CONNECTION TIMEOUT": {"15"}, "TIMEOUT": {"15"}}
		// SID targets (Oracle 11g XE) have no service name, so the admin session needs the SID.
		if base.ServiceName == "" && base.SID != "" {
			q.Set("SID", base.SID)
		}
		if strings.EqualFold(adminUser, "SYS") {
			q.Set("DBA PRIVILEGE", "SYSDBA")
		}
		adminURL.RawQuery = q.Encode()

		adminDB := sql.OpenDB(goora.NewConnector(adminURL.String()))
		defer func() { _ = adminDB.Close() }()
		adminDB.SetMaxOpenConns(1)

		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if err := adminDB.PingContext(ctx); err != nil {
			t.Fatalf("admin connection failed: %s", safeError(err))
		}

		const (
			lockedUser  = "CG_IT_RESIL_LOCK"
			expiredUser = "CG_IT_RESIL_EXP"
			throwawayPW = "CgResilTest#2026"
		)

		dropUser := func(user string) {
			dropCtx, dropCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer dropCancel()
			_, _ = adminDB.ExecContext(dropCtx, "DROP USER "+user+" CASCADE")
		}
		// Clean up any leftovers from a prior interrupted run, and always drop on exit.
		dropUser(lockedUser)
		dropUser(expiredUser)
		t.Cleanup(func() {
			dropUser(lockedUser)
			dropUser(expiredUser)
		})

		setupStmts := []string{
			fmt.Sprintf(`CREATE USER %s IDENTIFIED BY "%s" ACCOUNT LOCK`, lockedUser, throwawayPW),
			fmt.Sprintf(`GRANT CREATE SESSION TO %s`, lockedUser),
			fmt.Sprintf(`CREATE USER %s IDENTIFIED BY "%s" PASSWORD EXPIRE`, expiredUser, throwawayPW),
			fmt.Sprintf(`GRANT CREATE SESSION TO %s`, expiredUser),
		}
		for _, stmt := range setupStmts {
			if _, err := adminDB.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("throwaway user setup failed: %s", safeError(err))
			}
		}

		// Verify locked account -> ORA-28000 friendly message.
		t.Run("LockedAccountORA28000", func(t *testing.T) {
			s := clonePluginSettings(base)
			s.User = lockedUser
			s.Secrets.Password = throwawayPW
			ds := newResilienceDatasource(t, s)

			hr, err := ds.CheckHealth(ctx, &backend.CheckHealthRequest{})
			if err != nil {
				t.Fatalf("CheckHealth returned Go error: %v", err)
			}
			if hr.Status != backend.HealthStatusError {
				t.Fatalf("expected HealthStatusError for locked account, got %v (%q)", hr.Status, hr.Message)
			}
			if !strings.Contains(hr.Message, "ORA-28000") || !strings.Contains(strings.ToLower(hr.Message), "locked") {
				t.Fatalf("unexpected locked account CheckHealth message: %q", hr.Message)
			}
			assertSanitizedMessage(t, hr.Message, s)

			qr := runQueryJSON(ctx, ds, "LOCK", "SELECT 1 FROM dual", "table")
			if qr.Error == nil {
				t.Fatal("expected QueryData to fail for locked account")
			}
			if !strings.Contains(qr.Error.Error(), "ORA-28000") || !strings.Contains(strings.ToLower(qr.Error.Error()), "locked") {
				t.Fatalf("unexpected locked account QueryData error: %q", qr.Error.Error())
			}
			assertSanitizedMessage(t, qr.Error.Error(), s)
		})

		// Verify expired password -> ORA-28001 friendly message.
		t.Run("ExpiredPasswordORA28001", func(t *testing.T) {
			s := clonePluginSettings(base)
			s.User = expiredUser
			s.Secrets.Password = throwawayPW
			ds := newResilienceDatasource(t, s)

			hr, err := ds.CheckHealth(ctx, &backend.CheckHealthRequest{})
			if err != nil {
				t.Fatalf("CheckHealth returned Go error: %v", err)
			}
			if hr.Status != backend.HealthStatusError {
				t.Fatalf("expected HealthStatusError for expired password, got %v (%q)", hr.Status, hr.Message)
			}
			if !strings.Contains(hr.Message, "ORA-28001") || !strings.Contains(strings.ToLower(hr.Message), "expired") {
				t.Fatalf("unexpected expired password CheckHealth message: %q", hr.Message)
			}
			assertSanitizedMessage(t, hr.Message, s)

			qr := runQueryJSON(ctx, ds, "EXP", "SELECT 1 FROM dual", "table")
			if qr.Error == nil {
				t.Fatal("expected QueryData to fail for expired password")
			}
			if !strings.Contains(qr.Error.Error(), "ORA-28001") || !strings.Contains(strings.ToLower(qr.Error.Error()), "expired") {
				t.Fatalf("unexpected expired password QueryData error: %q", qr.Error.Error())
			}
			assertSanitizedMessage(t, qr.Error.Error(), s)
		})
	})
}
