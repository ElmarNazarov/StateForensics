package sources

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// --- stream fixtures (SF-FR-03 stream adapters, lab fixture form) ---

// Fixture lines may be full envelopes (with or without an explicit offset) or bare values;
// offsets are assigned per partition, blank lines are ignored, discovery samples partitions
// and fields, and a declared consumer group is ignored with a warning.
func TestSrcStreamFixtureFormsAndDiscover(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "mixed.jsonl", strings.Join([]string{
		"{\"topic\":\"wms\",\"partition\":1,\"value\":{\"event_id\":\"A\",\"qty\":1}}",
		"",
		"{\"topic\":\"wms\",\"partition\":1,\"value\":{\"event_id\":\"B\",\"qty\":2}}",
		"{\"partition\":0,\"value\":{\"event_id\":\"C\"}}",
		"{\"event_id\":\"D\",\"customer_email\":\"x@example.test\"}",
		"not json at all",
	}, "\n"))
	spec := domain.SourceSpec{SourceID: "wms", Adapter: "kafka-v1", Location: "mixed.jsonl", EventID: domain.EventIDSpec{Field: "event_id"},
		Scope: domain.SourceScope{EntityType: "reservation", Topics: []string{"wms"}, ConsumerGroup: "prod-consumers"}}
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	d, err := c.Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d.Sample != 4 || strings.Join(d.Partitions, ",") != "wms:1,fixture:0" {
		t.Fatalf("discovery sample/partitions: %d %v", d.Sample, d.Partitions)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "consumerGroup is ignored") {
		t.Fatalf("consumer group warning: %v", d.Warnings)
	}
	if d.PIIPreview["customer_email"] != "pii?" || len(d.ReadScopes) != 1 || d.ReadScopes[0] != "consume:wms (no group commit)" {
		t.Fatalf("pii preview / scopes: %v %v", d.PIIPreview, d.ReadScopes)
	}
	recs, rejects, _, last := readAll(t, mustOpenSrc(t, spec, dir), 10)
	if len(recs) != 4 || len(rejects) != 1 || !strings.HasPrefix(rejects[0].Reason, "malformed JSON message") {
		t.Fatalf("records %d rejects %+v", len(recs), rejects)
	}
	if last.Next["wms:1"] != "2" || last.Next["fixture:0"] != "3" {
		t.Fatalf("offsets are assigned per partition: %v", last.Next)
	}
}

func mustOpenSrc(t *testing.T, spec domain.SourceSpec, dir string) Connector {
	t.Helper()
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// Debezium decoding: TRUNCATE without state is kept, events without state are rejected,
// MySQL binlog positions and GTIDs become (digest) event ids and transaction refs, and an event with
// no source block falls back to the partition offset.
func TestSrcDebeziumDecodeVariants(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "cdc.jsonl", strings.Join([]string{
		"{\"topic\":\"erp.orders\",\"offset\":0,\"value\":{\"op\":\"c\",\"after\":{\"id\":\"O-1\"},\"source\":{\"gtid\":\"uuid:7\",\"file\":\"binlog.000003\",\"pos\":154,\"snapshot\":\"first\"}}}",
		"{\"topic\":\"erp.orders\",\"offset\":1,\"value\":{\"op\":\"t\",\"source\":{\"xid\":9}}}",
		"{\"topic\":\"erp.orders\",\"offset\":2,\"value\":{\"op\":\"u\",\"source\":{}}}",
		"{\"topic\":\"erp.orders\",\"offset\":3,\"value\":{\"op\":\"c\",\"after\":{\"id\":\"O-2\"}}}",
		"{\"topic\":\"erp.orders\",\"offset\":4,\"value\":\"   \"}",
	}, "\n"))
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-mysql-v1", Location: "cdc.jsonl", Scope: domain.SourceScope{EntityType: "order"}}
	pg, err := mustOpenSrc(t, spec, dir).ReadPage(context.Background(), nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Records) != 3 || len(pg.Rejects) != 2 || pg.Rejects[0].Reason != "debezium event without before/after state" || !strings.HasPrefix(pg.Rejects[1].Reason, "malformed JSON message") {
		t.Fatalf("records %d rejects %+v", len(pg.Records), pg.Rejects)
	}
	r0, r1, r2 := pg.Records[0], pg.Records[1], pg.Records[2]
	if *r0.TransactionRef != "uuid:7" || !strings.HasPrefix(*r0.EventID, "dbz:") || len(*r0.EventID) != 36 || *r0.Op != "CREATE" {
		t.Fatalf("binlog record: %v %v %v", *r0.TransactionRef, *r0.EventID, *r0.Op)
	}
	if pg.Boundary["erp.orders:0"] != "" && !strings.HasPrefix(pg.Boundary["erp.orders:0"], "snapshot-") {
		t.Fatalf("boundary: %v", pg.Boundary)
	}
	if *r1.Op != "TRUNCATE" || *r1.TransactionRef != "9" || *r1.EventID != "erp.orders:0:1" {
		t.Fatalf("truncate: %v %v %v", *r1.Op, *r1.TransactionRef, *r1.EventID)
	}
	if *r2.EventID != "erp.orders:0:3" || r2.TransactionRef != nil {
		t.Fatalf("no source block: %v", *r2.EventID)
	}
}

// Kafka locations: every broker must be allowlisted, approved topics are required, and an
// unreachable broker makes the read an infrastructure error, never an empty read.
func TestSrcKafkaLocationValidationAndUnreachableBroker(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "k", Adapter: "kafka-v1", Location: "kafka://127.0.0.1:1,evil.test:9092", Scope: domain.SourceScope{Topics: []string{"orders"}}}
	if _, err := Open(spec, Env{AllowHosts: []string{"127.0.0.1"}}); err == nil || !strings.Contains(err.Error(), "evil.test:9092") {
		t.Fatalf("unlisted broker: %v", err)
	}
	spec.Location = "kafka://127.0.0.1:1"
	spec.Scope.Topics = nil
	if _, err := Open(spec, Env{AllowHosts: []string{"127.0.0.1"}}); err == nil || !strings.Contains(err.Error(), "scope.topics") {
		t.Fatalf("topics required: %v", err)
	}
	spec.Scope.Topics = []string{"orders"}
	c, err := Open(spec, Env{AllowHosts: []string{"127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_, err = c.ReadPage(ctx, nil, 10)
	var re *ReadError
	if !errors.As(err, &re) || (re.Code != "network" && re.Code != "timeout") {
		t.Fatalf("unreachable broker must be an infrastructure read error: %#v", err)
	}
	spec.Location = "missing.jsonl"
	if _, err := Open(spec, Env{ImportRoot: t.TempDir()}); err == nil || err.Error() != "location not readable" {
		t.Fatalf("missing fixture: %v", err)
	}
}

// --- Vault (SF-NFR-13) ---

// Vault over TLS with a configured CA bundle; error answers are reported without secrets.
func TestSrcVaultTLSAndErrorAnswers(t *testing.T) {
	status := http.StatusOK
	body := "{\"data\":{\"data\":{\"value\":\"tls-secret\"}}}"
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the untrusted-certificate attempt logs a handshake error
	srv.StartTLS()
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("hvs.synthetic-src"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := NewVaultKV(VaultConfig{Addr: srv.URL, TokenFile: tokenFile, CAFile: caFile})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := v.Read(context.Background(), "prj_a", "erp", "value"); err != nil || s != "tls-secret" {
		t.Fatalf("tls read: %q %v", s, err)
	}
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusInternalServerError, "{}", "Vault answered HTTP 500"},
		{http.StatusOK, "{\"data\":{}}", "no KV v2 data"},
		{http.StatusOK, "not json", "no KV v2 data"},
	} {
		status, body = tc.status, tc.body
		if _, err := v.Read(context.Background(), "prj_a", "erp", "value"); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hvs.") {
			t.Fatalf("%d %s: %v", tc.status, tc.body, err)
		}
	}
	// Without the CA bundle the self-signed certificate is not trusted.
	plain, err := NewVaultKV(VaultConfig{Addr: srv.URL, TokenFile: tokenFile, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Read(context.Background(), "prj_a", "erp", "value"); err == nil || !strings.Contains(err.Error(), "Vault is unreachable") {
		t.Fatalf("untrusted certificate: %v", err)
	}
	if InfraCode(errors.New("x509: certificate signed by unknown authority")) != "tls" {
		t.Fatal("tls failures are classified as tls")
	}
}

// Vault configuration and token-file problems are reported clearly and never call Vault.
func TestSrcVaultConfigAndTokenProblems(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "ca.txt")
	_ = os.WriteFile(notPEM, []byte("no certificate here"), 0o600)
	tok := filepath.Join(dir, "token")
	_ = os.WriteFile(tok, []byte("hvs.a hvs.b"), 0o600)
	for _, tc := range []struct {
		cfg  VaultConfig
		want string
	}{
		{VaultConfig{Addr: "::bad", TokenFile: tok}, "must be an http(s) URL"},
		{VaultConfig{Addr: "https://vault.test", TokenFile: tok, CAFile: filepath.Join(dir, "missing.pem")}, "SF_VAULT_CACERT cannot be read"},
		{VaultConfig{Addr: "https://vault.test", TokenFile: tok, CAFile: notPEM}, "holds no PEM certificate"},
		{VaultConfig{Addr: "https://vault.test", TokenFile: tok, Mount: "a/b/c/d/e"}, "SF_VAULT_KV_MOUNT"},
	} {
		if _, err := NewVaultKV(tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%+v: want %q, got %v", tc.cfg, tc.want, err)
		}
	}
	v, err := NewVaultKV(VaultConfig{Addr: "http://localhost:1", TokenFile: tok, Timeout: time.Second})
	if err != nil {
		t.Fatalf("plaintext to localhost is allowed: %v", err)
	}
	ctx := context.Background()
	if _, err := v.Read(ctx, "prj_a", "erp", "value"); err == nil || !strings.Contains(err.Error(), "single token") {
		t.Fatalf("multi-token file: %v", err)
	}
	if _, err := v.Read(ctx, "", "erp", "value"); err == nil || !strings.Contains(err.Error(), "project scope") {
		t.Fatalf("project scope: %v", err)
	}
	if _, err := v.Read(ctx, "prj_a", "../x", "value"); err == nil || err.Error() != "invalid vault reference" {
		t.Fatalf("path traversal: %v", err)
	}
	_ = os.WriteFile(tok, []byte("hvs.synthetic-src"), 0o600)
	if _, err := v.Read(ctx, "prj_a", "erp", "value"); err == nil || !strings.Contains(err.Error(), "Vault is unreachable at localhost:1") {
		t.Fatalf("unreachable vault: %v", err)
	}
	_ = os.Remove(tok)
	if _, err := v.Read(ctx, "prj_a", "erp", "value"); err == nil || !strings.Contains(err.Error(), "token file cannot be read") || strings.Contains(err.Error(), dir) {
		t.Fatalf("missing token file: %v", err)
	}
	if _, _, p := ParseVaultRef("env://SF_SECRET_X"); p != "not a vault:// reference" {
		t.Fatalf("non-vault ref: %q", p)
	}
	if _, _, p := ParseVaultRef("vault://" + strings.Repeat("a/", 17) + "a"); p == "" {
		t.Fatal("too many path segments must be refused")
	}
}

// --- egress (SF-NFR-13) ---

// Database DSNs: malformed DSNs, unix sockets (only with "*") and hosts outside the allowlist
// are refused for both engines; AMQP URLs need an allowlisted host.
func TestSrcCheckDSNHostsAndBrokerURL(t *testing.T) {
	for _, tc := range []struct {
		driver, dsn string
		allow       []string
		wantErr     string
	}{
		{"mysql", "not a dsn@@", nil, "valid MySQL DSN"},
		{"mysql", "ro:pw@unix(/var/run/mysqld.sock)/erp", []string{"db.test"}, "mysql network \"unix\""},
		{"mysql", "ro:pw@unix(/var/run/mysqld.sock)/erp", []string{"*"}, ""},
		{"mysql", "ro:pw@tcp(db.test)/erp", []string{"db.test"}, ""},
		{"mysql", "ro:pw@tcp(db.test:3306)/erp", []string{"db.test:3306"}, ""},
		{"mysql", "ro:pw@tcp(other.test:3306)/erp", []string{"db.test"}, "not in the approved egress allowlist"},
		{"pgx", "postgres://ro:pw@db.test:5432/erp?sslmode=invalid-mode", []string{"db.test"}, "valid PostgreSQL DSN"},
		{"pgx", "host=/var/run/postgresql user=ro dbname=erp", []string{"db.test"}, "unix-socket"},
		{"pgx", "host=/var/run/postgresql user=ro dbname=erp", []string{"*"}, ""},
		{"pgx", "postgres://ro:pw@db.test,db2.test/erp", []string{"db.test"}, "db2.test"},
	} {
		err := checkDSNHosts(tc.driver, tc.dsn, tc.allow)
		if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s %q allow=%v: got %v, want %q", tc.driver, tc.dsn, tc.allow, err, tc.wantErr)
		}
	}
	if err := checkURLHost("amqp://", []string{"*"}); err == nil || !strings.Contains(err.Error(), "amqp(s)://") {
		t.Fatalf("empty amqp host: %v", err)
	}
	if err := checkURLHost("amqps://mq.test:5671/vh", []string{"mq.test"}); err != nil {
		t.Fatalf("allowlisted broker: %v", err)
	}
	if addrAllowed("", "80", []string{"*"}) || addrAllowed("[]", "", []string{"*"}) {
		t.Fatal("an empty host is never allowed")
	}
	if !hostPortAllowed("[::1]:9092", []string{"::1"}) || hostPortAllowed("bad:addr:x", []string{"other"}) {
		t.Fatal("host:port forms")
	}
}

// Redirects: at most 10 hops, only http(s), and the caller's own redirect policy still runs
// after the egress checks.
func TestSrcEgressClientRedirectPolicy(t *testing.T) {
	called := 0
	inner := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { called++; return errors.New("inner policy") }}
	c := egressClient(inner, []string{"ok.test"})
	req := func(raw string) *http.Request {
		u, _ := url.Parse(raw)
		return &http.Request{URL: u}
	}
	via := []*http.Request{req("http://ok.test/a")}
	if err := c.CheckRedirect(req("http://ok.test/b"), via); err == nil || err.Error() != "inner policy" || called != 1 {
		t.Fatalf("inner policy must run: %v (%d)", err, called)
	}
	if err := c.CheckRedirect(req("ftp://ok.test/b"), via); !errors.Is(err, errRedirectNotAllowed) {
		t.Fatalf("non-http redirect: %v", err)
	}
	many := make([]*http.Request, 10)
	for i := range many {
		many[i] = req("http://ok.test/")
	}
	if err := c.CheckRedirect(req("http://ok.test/b"), many); err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Fatalf("redirect limit: %v", err)
	}
	if d := egressClient(nil, nil); d.Timeout != 30*time.Second || d.CheckRedirect(req("http://x.test/"), nil) == nil {
		t.Fatal("default client: timeout and deny-all redirects")
	}
}

// --- read error classification (INFRA_ERROR vs data gap) ---

type srcNetErr struct{ timeout bool }

func (e srcNetErr) Error() string   { return "net failure" }
func (e srcNetErr) Timeout() bool   { return e.timeout }
func (e srcNetErr) Temporary() bool { return false }

var _ net.Error = srcNetErr{}

func TestSrcInfraCodeAndHTTPStatusClassification(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{context.Canceled, ""},
		{os.ErrDeadlineExceeded, "timeout"},
		{fmt.Errorf("wrapped: %w", srcNetErr{timeout: true}), "timeout"},
		{srcNetErr{}, "network"},
		{errors.New("tls: handshake failure"), "tls"},
		{errors.New("read: i/o timeout"), "timeout"},
		{errors.New("pq: password authentication failed for user"), "auth"},
		{errors.New("dial tcp: connection refused"), "network"},
		{errors.New("malformed row"), ""},
		{&ReadError{Code: "auth", Msg: "x"}, "auth"},
	} {
		if got := InfraCode(tc.err); got != tc.want {
			t.Errorf("InfraCode(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	for _, tc := range []struct {
		status int
		err    error
		want   string
	}{
		{401, nil, "auth"}, {403, nil, "auth"}, {429, nil, "network"}, {503, nil, "network"},
		{0, errors.New("tls: bad certificate"), "tls"}, {0, errors.New("odd"), "network"}, {404, nil, ""},
	} {
		if got := httpStatusCode(tc.status, tc.err); got != tc.want {
			t.Errorf("httpStatusCode(%d, %v) = %q, want %q", tc.status, tc.err, got, tc.want)
		}
	}
}

// --- webhooks (push sources) ---

type srcFailNonces struct{ released []string }

func (n *srcFailNonces) Seen(_ context.Context, key string, _ time.Duration, _ time.Time) (bool, error) {
	if strings.Contains(key, "nonce") {
		return false, errors.New("store offline")
	}
	return false, nil
}
func (n *srcFailNonces) Release(_ context.Context, key string) error {
	n.released = append(n.released, key)
	return nil
}

func TestSrcWebhookEdgeCases(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "wh", Adapter: "webhook-v1"}
	c, err := Open(spec, Env{})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := c.Discover(context.Background())
	if len(d.ReadScopes) != 1 || d.ReadScopes[0] != "inbound POST /v1/webhooks/wh" || d.Partitions[0] != "webhook" {
		t.Fatalf("webhook discovery: %+v", d)
	}
	pg, _ := c.ReadPage(context.Background(), nil, 10)
	if !pg.Done || pg.Method != "push" || len(pg.Records) != 0 {
		t.Fatalf("webhook pages are empty: %+v", pg)
	}
	secret := []byte("s3cret-src")
	now := fixedNow()
	ctx := context.Background()
	body := []byte("[{\"order\":\"O-1\"},{\"order\":\"O-2\"}]")
	sig := SignWebhook(secret, now, body)
	recs, err := VerifyWebhook(ctx, spec, secret, sig, "", body, now, &MemNonces{})
	if err != nil || len(recs) != 2 || !strings.HasPrefix(*recs[1].EventID, "wh:") || !strings.HasSuffix(*recs[1].EventID, ":1") {
		t.Fatalf("array body without event ids: %v %v", recs, err)
	}
	if _, err := VerifyWebhook(ctx, spec, nil, sig, "", body, now, &MemNonces{}); !errors.Is(err, ErrWebhookSignature) {
		t.Fatal("empty secret must refuse")
	}
	if _, err := VerifyWebhook(ctx, spec, secret, "t=abc,v1=00", "", body, now, &MemNonces{}); !errors.Is(err, ErrWebhookSignature) {
		t.Fatal("non-numeric timestamp must refuse")
	}
	if _, err := VerifyWebhook(ctx, spec, secret, sig, "", body, now, nil); err == nil || !strings.Contains(err.Error(), "replay store unavailable") {
		t.Fatalf("no replay store: %v", err)
	}
	bad := []byte("{not json")
	if _, err := VerifyWebhook(ctx, spec, secret, SignWebhook(secret, now, bad), "", bad, now, &MemNonces{}); err == nil || !strings.HasPrefix(err.Error(), "malformed webhook body") {
		t.Fatalf("malformed body: %v", err)
	}
	fn := &srcFailNonces{}
	if _, err := VerifyWebhook(ctx, spec, secret, sig, "nonce-1", body, now, fn); err == nil || !strings.Contains(err.Error(), "store offline") {
		t.Fatalf("store failure: %v", err)
	}
	if len(fn.released) == 0 {
		t.Fatal("keys recorded before the store failure must be released")
	}
	// Expired keys are forgotten after the replay window.
	n := &MemNonces{}
	if seen, _ := n.Seen(ctx, "k", time.Minute, now); seen {
		t.Fatal("first sighting")
	}
	if seen, _ := n.Seen(ctx, "k", time.Minute, now.Add(2*time.Minute)); seen {
		t.Fatal("an expired key is not a replay")
	}
}

// --- file sources (SF-FR-03) ---

// srcXLSX builds a workbook with the given sheets (first row = header).
func srcXLSX(t *testing.T, dir, name string, sheets map[string][][]any) {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	first := true
	for sheet, rows := range sheets {
		if first {
			if err := f.SetSheetName("Sheet1", sheet); err != nil {
				t.Fatal(err)
			}
			first = false
		} else if _, err := f.NewSheet(sheet); err != nil {
			t.Fatal(err)
		}
		for i, r := range rows {
			cell, _ := excelize.CoordinatesToCellName(1, i+1)
			if err := f.SetSheetRow(sheet, cell, &r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.SaveAs(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func srcZip(t *testing.T, dir, name string, files map[string][]byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, b := range files {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(b)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSrcFileSourceLimitsAndMalformedInput(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "big.csv", "id,qty\n1,2\n")
	writeFile(t, dir, "empty.csv", "")
	writeFile(t, dir, "wide.csv", "a,b,c\n1,2,3\n")
	writeFile(t, dir, "bad.json", "[{\"id\":1},")
	writeFile(t, dir, "wide.jsonl", "{\"a\":1,\"b\":2,\"c\":3}\n{\"a\":1}\n")
	writeFile(t, dir, "limit-mismatch.csv", "id,qty\n1,2\n3\n")
	writeFile(t, dir, "limit-malformed.csv", "id,qty\n1,2\n\"x,4\n")
	writeFile(t, dir, "limit-utf8.csv", "id,qty\n1,2\n\xff,3\n")
	writeFile(t, dir, "limit-ok.csv", "id,qty\n1,2\n3,4\n")
	writeFile(t, dir, "limit.json", "[{\"id\":1},{\"id\":2}]")
	srcZip(t, dir, "macro.xlsx", map[string][]byte{"xl/vbaProject.bin": []byte("vba")})
	srcZip(t, dir, "bomb.xlsx", map[string][]byte{"xl/worksheets/sheet1.xml": bytes.Repeat([]byte("a"), 1<<20)})
	srcZip(t, dir, "junk.xlsx", map[string][]byte{"hello.txt": []byte("not a workbook")})
	for _, tc := range []struct {
		adapter, file string
		limits        domain.Limits
		want          string
	}{
		{"csv-v1", "big.csv", domain.Limits{MaxBytes: 4}, "exceeds limit of 4 bytes"},
		{"csv-v1", "empty.csv", domain.Limits{}, "csv header"},
		{"csv-v1", "wide.csv", domain.Limits{MaxColumns: 2}, "too many columns (3)"},
		{"json-v1", "bad.json", domain.Limits{}, "malformed JSON array"},
		{"csv-v1", "limit-mismatch.csv", domain.Limits{MaxRows: 1}, "1"},
		{"csv-v1", "limit-malformed.csv", domain.Limits{MaxRows: 1}, "1"},
		{"csv-v1", "limit-utf8.csv", domain.Limits{MaxRows: 1}, "1"},
		{"csv-v1", "limit-ok.csv", domain.Limits{MaxRows: 1}, "1"},
		{"json-v1", "limit.json", domain.Limits{MaxRows: 1}, "1"},
		{"xlsx-v1", "macro.xlsx", domain.Limits{}, "macro-enabled workbook refused"},
		{"xlsx-v1", "bomb.xlsx", domain.Limits{}, "zip bomb guard"},
		{"xlsx-v1", "junk.xlsx", domain.Limits{MaxBytes: 4096}, "xlsx"},
		{"xlsx-v1", "big.csv", domain.Limits{}, "not a valid xlsx archive"},
	} {
		spec := domain.SourceSpec{SourceID: "f", Adapter: tc.adapter, Location: tc.file, Limits: tc.limits}
		_, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: want error containing %q, got %v", tc.adapter, tc.file, tc.want, err)
		}
	}
	// JSON rows with more fields than the column limit are quarantined, not dropped.
	c := mustOpenSrcSpec(t, domain.SourceSpec{SourceID: "f", Adapter: "jsonl-v1", Location: "wide.jsonl", Limits: domain.Limits{MaxColumns: 2}}, dir)
	recs, rejects, _, _ := readAll(t, c, 0)
	if len(recs) != 1 || len(rejects) != 1 || rejects[0].Reason != "too_many_fields" {
		t.Fatalf("wide json rows: %d %+v", len(recs), rejects)
	}
	if _, err := c.ReadPage(context.Background(), map[string]string{"file:" + strings.Repeat("0", 12): "x"}, 1); err != nil {
		t.Fatalf("a cursor of another partition is ignored: %v", err)
	}
}

func mustOpenSrcSpec(t *testing.T, spec domain.SourceSpec, dir string) Connector {
	t.Helper()
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// JSON values keep their JSON meaning (null stays nil, booleans become true/false), and an
// invalid cursor is refused.
func TestSrcJSONValuesAndInvalidCursor(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "v.jsonl", "{\"id\":\"1\",\"active\":true,\"note\":null,\"tags\":[\"a\",1]}\n")
	c := mustOpenSrcSpec(t, domain.SourceSpec{SourceID: "f", Adapter: "jsonl-v1", Location: "v.jsonl"}, dir)
	recs, _, _, last := readAll(t, c, 0)
	if len(recs) != 1 {
		t.Fatalf("records: %d", len(recs))
	}
	f := recs[0].Fields
	if *f["active"] != "true" || f["note"] != nil || *f["tags"] != "[\"a\",1]" {
		t.Fatalf("json values: active=%v note=%v tags=%v", *f["active"], f["note"], *f["tags"])
	}
	for k := range last.Next {
		if _, err := c.ReadPage(context.Background(), map[string]string{k: "-1"}, 1); err == nil || err.Error() != "invalid cursor" {
			t.Fatalf("negative cursor: %v", err)
		}
	}
}

// Workbook sheets: a missing approved sheet and an empty sheet are errors, too many header
// columns are refused, and short rows give nil fields.
func TestSrcXLSXSheetProblems(t *testing.T) {
	dir := t.TempDir()
	srcXLSX(t, dir, "book.xlsx", map[string][][]any{"Orders": {{"order_no", "qty", "note"}, {"O-1", 2}}})
	srcXLSX(t, dir, "empty.xlsx", map[string][][]any{"Orders": {}})
	c := mustOpenSrcSpec(t, domain.SourceSpec{SourceID: "x", Adapter: "xlsx-v1", Location: "book.xlsx"}, dir)
	recs, _, _, _ := readAll(t, c, 0)
	if len(recs) != 1 || *recs[0].Fields["order_no"] != "O-1" || recs[0].Fields["note"] != nil {
		t.Fatalf("short row: %+v", recs)
	}
	for _, tc := range []struct {
		file   string
		tables []string
		cols   int
		want   string
	}{
		{"book.xlsx", []string{"Missing"}, 0, "sheet \"Missing\""},
		{"empty.xlsx", nil, 0, "empty sheet \"Orders\""},
		{"book.xlsx", nil, 2, "too many columns"},
	} {
		spec := domain.SourceSpec{SourceID: "x", Adapter: "xlsx-v1", Location: tc.file, Scope: domain.SourceScope{Tables: tc.tables}, Limits: domain.Limits{MaxColumns: tc.cols}}
		if _, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %v: want %q, got %v", tc.file, tc.tables, tc.want, err)
		}
	}
}

// --- connector helpers ---

func TestSrcOpenAndRecordMapping(t *testing.T) {
	if _, err := Open(domain.SourceSpec{Adapter: "ftp-v1"}, Env{}); err == nil || !strings.Contains(err.Error(), "unsupported adapter") {
		t.Fatalf("unknown adapter: %v", err)
	}
	spec := domain.SourceSpec{SourceID: "s", Keys: map[string][]string{"order": {"id"}}, EventID: domain.EventIDSpec{OffsetField: "off", PartitionField: "part"},
		FieldClassifications: map[string]string{"customer": "pii"}}
	if DefaultEntityType(spec) != "order" {
		t.Fatal("single key type is the default entity type")
	}
	off, part := "42", "p7"
	r := buildRecord(spec, "p0", "1", map[string]*string{"off": &off, "part": &part, "id": sp("O-1")}, fixedNow())
	if *r.Offset != "42" || r.Partition != "p7" || r.Fields["off"] != nil {
		t.Fatalf("declared offset/partition fields: %+v", r)
	}
	pv := piiPreview(spec, []string{"customer", "phone_number", "qty"})
	if pv["customer"] != "pii" || pv["phone_number"] != "pii?" || len(pv) != 2 {
		t.Fatalf("pii preview: %v", pv)
	}
	if et := EntityTypes(domain.SourceSpec{Keys: map[string][]string{"a": nil, "b": nil}, Scope: domain.SourceScope{EntityTypeMap: map[string]string{"t": "c"}}}); strings.Join(et, ",") != "c" {
		t.Fatalf("undetermined default is not listed: %v", et)
	}
}

func TestSrcSecretResolutionProblems(t *testing.T) {
	root := t.TempDir()
	e := EnvSecrets{FileRoot: root}
	if _, err := e.Resolve("env://SF_SECRET_SRC_UNSET_TEST"); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("unset env secret: %v", err)
	}
	if _, err := e.Resolve("file://missing-src-secret"); err == nil || !strings.Contains(err.Error(), "missing-src-secret") {
		t.Fatalf("missing file secret: %v", err)
	}
	if p := SecretRefProblemFor("", "ftp://x"); !strings.Contains(p, "unsupported secret reference scheme") {
		t.Fatalf("unknown scheme: %q", p)
	}
	if p := SecretRefProblemFor("", "file://.."); !strings.Contains(p, "file://<name>") {
		t.Fatalf("file ref base: %q", p)
	}
	if _, err := SafeJoin(root, "a/../../x"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("traversal: %v", err)
	}
	prot := filepath.Join(root, "protected")
	if err := os.MkdirAll(prot, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, prot, "token.csv", "a\n1\n")
	_, err := Open(domain.SourceSpec{SourceID: "f", Adapter: "csv-v1", Location: "protected/token.csv"}, Env{ImportRoot: root, Protected: []string{"", prot}})
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("protected path: %v", err)
	}
}
