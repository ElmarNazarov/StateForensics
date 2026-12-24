package sources

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// openFile opens a file source over a synthetic fixture written into a temporary import root.
func openFile(t *testing.T, adapter, name string, body []byte, limits domain.Limits) (Connector, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return Open(domain.SourceSpec{SourceID: "s", Adapter: adapter, Location: name, Limits: limits}, Env{ImportRoot: dir, Now: fixedNow})
}

func mustOpenFile(t *testing.T, adapter, name string, body []byte) Connector {
	t.Helper()
	c, err := openFile(t, adapter, name, body, domain.Limits{})
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	return c
}

func TestCSVParseErrorInFirstFieldIsQuarantined(t *testing.T) {
	c := mustOpenFile(t, "csv-v1", "p.csv", []byte("id,amount\n\"1\"x,10\n2,20\n"))
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 1 || len(rej) != 1 {
		t.Fatalf("want 1 record + 1 reject, got %d/%d (%+v)", len(recs), len(rej), rej)
	}
	if *recs[0].Fields["amount"] != "20" {
		t.Fatalf("row after the malformed one not read: %+v", recs[0].Fields)
	}
	r := rej[0]
	if r.Reason != "malformed_csv_row" || string(r.Raw) != "\"1\"x,10" || r.Offset != "line:2" || r.Index != 0 {
		t.Fatalf("unexpected reject %+v raw=%q", r, r.Raw)
	}
	if r.RawDigest != digest(r.Raw) {
		t.Fatal("raw digest does not cover the raw row")
	}
}

func TestCSVRejectRawHoldsRowBytes(t *testing.T) {
	body := "id,amount\r\n1,10\r\n2,20,extra\r\n\"3\",\"multi\nline\",x\r\n4,40\r\n"
	c := mustOpenFile(t, "csv-v1", "r.csv", []byte(body))
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 2 || len(rej) != 2 {
		t.Fatalf("got %d recs, rejects %+v", len(recs), rej)
	}
	if rej[0].Reason != "column_count_mismatch" || string(rej[0].Raw) != "2,20,extra" || rej[0].Offset != "line:3" {
		t.Fatalf("bad reject %+v raw=%q", rej[0], rej[0].Raw)
	}
	if string(rej[1].Raw) != "\"3\",\"multi\nline\",x" || rej[1].Offset != "line:4" {
		t.Fatalf("bad multi-line reject %+v raw=%q", rej[1], rej[1].Raw)
	}
}

func TestCSVFormulaLikeCellsQuarantined(t *testing.T) {
	risky := []string{"=SUM(A1)", "@SUM(1)", "+cmd|' /C calc'!A0", "-2+3+cmd|'!A1", " =1+1", "\t=HYPERLINK(\"x\")", "+A1", "-SUM(1)"}
	safe := []string{"-5", "-12.50", "+7 999 123 45 67", "a-b", "x=y", "", "-", "+"}
	var b strings.Builder
	b.WriteString("id,v\n")
	for i, v := range append(append([]string{}, risky...), safe...) {
		b.WriteString(strings.Repeat("r", i+1) + ",\"" + strings.ReplaceAll(v, "\"", "\"\"") + "\"\n")
	}
	c := mustOpenFile(t, "csv-v1", "f.csv", []byte(b.String()))
	recs, rej, _, _ := readAll(t, c, 100)
	if len(rej) != len(risky) || len(recs) != len(safe) {
		t.Fatalf("want %d rejects + %d records, got %d/%d (%+v)", len(risky), len(safe), len(rej), len(recs), rej)
	}
	for _, r := range rej {
		if r.Reason != "formula_like_cell" {
			t.Fatalf("unexpected reason %q", r.Reason)
		}
	}
	for i, r := range recs {
		if *r.Fields["v"] != safe[i] {
			t.Fatalf("safe value changed: %q != %q", *r.Fields["v"], safe[i])
		}
	}
}

func TestJSONLStrictDecodingQuarantines(t *testing.T) {
	lines := []string{
		`{"id":"1"}{"id":"2"}`,
		"{\"id\":\"\xff\"}",
		`{"id":"3","id":"4"}`,
		`{"a.b":"1","a":{"b":"2"}}`,
		`{"id":"5","a":{"b":"x"}}`,
	}
	c := mustOpenFile(t, "jsonl-v1", "s.jsonl", []byte(strings.Join(lines, "\n")+"\n"))
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 1 || len(rej) != 4 {
		t.Fatalf("want 1 record + 4 rejects, got %d/%d (%+v)", len(recs), len(rej), rej)
	}
	if *recs[0].Fields["a.b"] != "x" {
		t.Fatalf("bad record %+v", recs[0].Fields)
	}
	want := []string{"trailing_json_data", "invalid_utf8", "duplicate_json_key", "field_name_collision"}
	for i, r := range rej {
		if r.Reason != want[i] || string(r.Raw) != lines[i] || r.Offset != "line:"+string(rune('1'+i)) {
			t.Fatalf("reject %d: %+v raw=%q, want reason %s", i, r, r.Raw, want[i])
		}
	}
}

func TestJSONArrayStrict(t *testing.T) {
	if _, err := openFile(t, "json-v1", "t.json", []byte(`[{"id":"1"}] {"id":"2"}`), domain.Limits{}); err == nil {
		t.Fatal("trailing data after a JSON array must fail the file")
	}
	if _, err := openFile(t, "json-v1", "u.json", []byte("[{\"id\":\"1\"}]\xff"), domain.Limits{}); err == nil {
		t.Fatal("invalid bytes after a JSON array must fail the file")
	}
	c := mustOpenFile(t, "json-v1", "a.json", []byte(`[{"id":"1","id":"2"},{"id":"3"},{"x.y":1,"x":{"y":2}}]`))
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 1 || len(rej) != 2 || rej[0].Reason != "duplicate_json_key" || string(rej[0].Raw) != `{"id":"1","id":"2"}` || rej[1].Reason != "field_name_collision" {
		t.Fatalf("got %d recs, rejects %+v", len(recs), rej)
	}
}

func TestOTLPRefusesAmbiguousJSON(t *testing.T) {
	good := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"t1","spanId":"s1","name":"a"}]}]}]}`
	for name, body := range map[string]string{
		"trailing":  good + `{"resourceSpans":[]}`,
		"duplicate": `{"resourceSpans":[],"resourceSpans":[{"scopeSpans":[]}]}`,
		"utf8":      strings.Replace(good, "\"a\"", "\"\xff\"", 1),
	} {
		if _, err := openFile(t, "otlp-json-v1", "t.json", []byte(body), domain.Limits{}); err == nil {
			t.Errorf("%s: ambiguous OTLP export must fail", name)
		}
	}
	if _, err := openFile(t, "otlp-json-v1", "t.json", []byte(good), domain.Limits{}); err != nil {
		t.Fatalf("valid export refused: %v", err)
	}
}

func saveXLSX(t *testing.T, build func(f *excelize.File)) []byte {
	t.Helper()
	f := excelize.NewFile()
	build(f)
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestXLSXRefusesInvalidHeaders(t *testing.T) {
	for name, header := range map[string][]any{
		"duplicate":         {"id", "id"},
		"duplicate-trimmed": {"id", " id "},
		"empty":             {"id", "", "amount"},
	} {
		b := saveXLSX(t, func(f *excelize.File) {
			_ = f.SetSheetRow("Sheet1", "A1", &header)
			_ = f.SetSheetRow("Sheet1", "A2", &[]any{"1", "2", "3"})
		})
		if _, err := openFile(t, "xlsx-v1", "h.xlsx", b, domain.Limits{}); err == nil || !strings.Contains(err.Error(), "header") {
			t.Errorf("%s header must be refused, got %v", name, err)
		}
	}
}

func TestXLSXCellsBeyondHeaderWidth(t *testing.T) {
	b := saveXLSX(t, func(f *excelize.File) {
		_ = f.SetSheetRow("Sheet1", "A1", &[]any{"id", "amount"})
		_ = f.SetSheetRow("Sheet1", "A2", &[]any{"1", "10"})
		_ = f.SetSheetRow("Sheet1", "A3", &[]any{"2", "20", "extra"})
		_ = f.SetSheetRow("Sheet1", "A4", &[]any{"3", "30"})
		_ = f.SetCellFormula("Sheet1", "E4", "A1*2")
		_ = f.SetSheetRow("Sheet1", "A5", &[]any{"4", "40"})
	})
	c := mustOpenFile(t, "xlsx-v1", "w.xlsx", b)
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 2 || len(rej) != 2 {
		t.Fatalf("got %d recs, rejects %+v", len(recs), rej)
	}
	if rej[0].Reason != "column_count_mismatch" || rej[1].Reason != "formula_cell" {
		t.Fatalf("unexpected rejects %+v", rej)
	}
	if *recs[1].Fields["amount"] != "40" {
		t.Fatalf("bad record %+v", recs[1].Fields)
	}
}

func TestXLSXUsedWidthBounded(t *testing.T) {
	b := saveXLSX(t, func(f *excelize.File) {
		_ = f.SetSheetRow("Sheet1", "A1", &[]any{"id", "amount"})
		_ = f.SetSheetRow("Sheet1", "A2", &[]any{"1", "10"})
		_ = f.SetCellValue("Sheet1", "H3", "far")
	})
	if _, err := openFile(t, "xlsx-v1", "w.xlsx", b, domain.Limits{MaxColumns: 4}); err == nil || !strings.Contains(err.Error(), "too many columns") {
		t.Fatalf("a sheet wider than limits.maxColumns must be refused, got %v", err)
	}
}

// zipWithEntry writes a zip whose single entry inflates to size bytes of zeros. The entry is
// streamed through the deflate writer, so neither side holds the expanded data in memory.
func zipWithEntry(t *testing.T, name string, size int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) { return flate.NewWriter(w, flate.BestCompression) })
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(w, zeroReader{}, size); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestXLSXZipBombRefused(t *testing.T) {
	bomb := zipWithEntry(t, "xl/worksheets/sheet1.xml", 64<<20)
	if len(bomb) > 1<<20 {
		t.Fatalf("fixture is not a compact bomb: %d bytes", len(bomb))
	}
	_, err := openFile(t, "xlsx-v1", "b.xlsx", bomb, domain.Limits{})
	if err == nil || !strings.Contains(err.Error(), "zip bomb guard") {
		t.Fatalf("decompression bomb must be refused by the ratio guard, got %v", err)
	}
}

func TestXLSXExpandedSizeRefused(t *testing.T) {
	// Entries whose compression ratio stays under the ratio guard but whose declared total
	// expansion exceeds four times limits.maxBytes.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range []string{"xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml"} {
		var comp bytes.Buffer
		fw, _ := flate.NewWriter(&comp, flate.BestCompression)
		_, _ = io.CopyN(fw, zeroReader{}, 100_000)
		_ = fw.Close()
		w, err := zw.CreateRaw(&zip.FileHeader{Name: n, Method: zip.Deflate, CompressedSize64: uint64(comp.Len()) * 6, UncompressedSize64: 100_000})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(comp.Bytes())
		_, _ = w.Write(make([]byte, comp.Len()*5))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	limit := int64(buf.Len()) + 100
	_, err := openFile(t, "xlsx-v1", "e.xlsx", buf.Bytes(), domain.Limits{MaxBytes: limit})
	if err == nil || !strings.Contains(err.Error(), "expanded workbook too large") {
		t.Fatalf("over-limit expansion must be refused, got %v (file %d bytes)", err, buf.Len())
	}
}

// SF-FR-03: an OTLP attribute never overwrites a span field or another attribute, and a value
// with more than one typed member is ambiguous: the span is quarantined, not read in map order.
func TestOTLPAttributeConflictIsQuarantined(t *testing.T) {
	body := `{"resourceSpans":[{"scopeSpans":[{"spans":[
		{"traceId":"t1","spanId":"s1","name":"ok","attributes":[{"key":"order_no","value":{"stringValue":"SO-1"}}]},
		{"traceId":"t1","spanId":"s2","name":"forged","attributes":[{"key":"span_id","value":{"stringValue":"s9"}}]},
		{"traceId":"t1","spanId":"s3","name":"twice","attributes":[{"key":"k","value":{"stringValue":"a"}},{"key":"k","value":{"stringValue":"b"}}]},
		{"traceId":"t1","spanId":"s4","name":"ambiguous","attributes":[{"key":"k","value":{"stringValue":"a","intValue":"1"}}]}
	]}]}]}`
	c, err := openFile(t, "otlp-json-v1", "t.json", []byte(body), domain.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	recs, rejects, _, _ := readAll(t, c, 10)
	if len(recs) != 1 || *recs[0].SpanRef != "s1" || len(rejects) != 3 {
		t.Fatalf("records %d rejects %+v", len(recs), rejects)
	}
	for _, r := range rejects {
		if r.Reason != "otlp_attribute_conflict" || len(r.Raw) == 0 {
			t.Fatalf("reject %+v", r)
		}
	}
}
