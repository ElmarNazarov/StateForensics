package sources

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"
	"golang.org/x/text/encoding/charmap"

	"github.com/stateforensics/stateforensics/internal/domain"
)

type row struct {
	fields map[string]*string
	reject string
	raw    []byte
	item   string // table/sheet the row came from (entity type routing)
}

type fileConnector struct {
	spec   domain.SourceSpec
	env    Env
	format string
	rows   []row
	digest string
	cols   []string
	warn   []string
	enc    string
}

// errRowLimit is the uniform row-limit refusal of every file format and SQL snapshots.
func errRowLimit(n int) error { return fmt.Errorf("row limit %d exceeded", n) }

// push appends a parsed or rejected row, refusing the file once it has more rows than
// limits.maxRows (every format counts rows the same way, rejected rows included).
func (c *fileConnector) push(r row) error {
	if m := c.spec.Limits.MaxRows; m > 0 && len(c.rows) >= m {
		return errRowLimit(m)
	}
	c.rows = append(c.rows, r)
	return nil
}

// decodeText converts a file in its declared encoding to UTF-8 (SF-FR-03). UTF-8 input is
// returned unchanged, so invalid sequences stay visible to the row checks.
func decodeText(b []byte, enc string) ([]byte, string, error) {
	switch strings.ToLower(enc) {
	case "", "utf-8", "utf8":
		return b, "utf-8", nil
	case "windows-1251", "cp1251":
		out, err := charmap.Windows1251.NewDecoder().Bytes(b)
		return out, "windows-1251", err
	case "latin1", "iso-8859-1":
		out, err := charmap.ISO8859_1.NewDecoder().Bytes(b)
		return out, "latin1", err
	}
	return nil, "", fmt.Errorf("unsupported encoding %q (utf-8, windows-1251, latin1)", enc)
}

func newFileConnector(spec domain.SourceSpec, env Env, format string) (*fileConnector, error) {
	p, err := env.importPath(spec.Location)
	if err != nil {
		return nil, fmt.Errorf("location %q: %w", spec.Location, err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("location not readable")
	}
	if fi.Size() > maxBytes(spec) {
		return nil, fmt.Errorf("file exceeds limit of %d bytes", maxBytes(spec))
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	c := &fileConnector{spec: spec, env: env, format: format, digest: digest(b)}
	switch format {
	case "csv":
		var text []byte
		if text, c.enc, err = decodeText(b, spec.Format.Encoding); err != nil {
			return nil, err
		}
		err = c.parseCSV(text)
	case "json":
		err = c.parseJSON(b)
	case "xlsx":
		err = c.parseXLSX(b)
	case "otlp":
		err = c.parseOTLP(b)
	}
	return c, err
}

func (c *fileConnector) partition() string { return "file:" + c.digest[7:19] }

func (c *fileConnector) Discover(context.Context) (Discovery, error) {
	return Discovery{
		Capabilities: SupportedAdapters[c.spec.Adapter], Fields: c.cols, EntityTypes: EntityTypes(c.spec),
		Partitions: []string{c.partition()}, Sample: len(c.rows), PIIPreview: piiPreview(c.spec, c.cols), Warnings: c.warn,
		ReadScopes: []string{"file:" + c.spec.Location},
	}, nil
}

func (c *fileConnector) ReadPage(_ context.Context, cursor map[string]string, limit int) (Page, error) {
	start := 0
	if v, ok := cursor[c.partition()]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Page{}, errors.New("invalid cursor")
		}
		start = n
	}
	if limit <= 0 {
		limit = 5000
	}
	end := min(start+limit, len(c.rows))
	// A file is a complete snapshot only when the source owner declares it so; otherwise its
	// completeness is unknown and absence of a record never becomes a confirmed mismatch.
	completeness := "unknown"
	if c.spec.Completeness == "declared-complete" || c.spec.Completeness == "partial" {
		completeness = c.spec.Completeness
	}
	pg := Page{Next: map[string]string{c.partition(): strconv.Itoa(end)}, Done: end >= len(c.rows), Completeness: completeness, Method: "file-import", Fresh: start == 0,
		Boundary: map[string]string{"input_digest": c.digest, "rows": strconv.Itoa(len(c.rows))}}
	if c.enc != "" {
		pg.Boundary["encoding"] = c.enc
	}
	now := c.env.Now()
	for i := start; i < end; i++ {
		r := c.rows[i]
		off := strconv.Itoa(i + 1)
		if r.reject != "" {
			pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: r.reject, RawDigest: digest(r.raw), Partition: c.partition(), Offset: off, Raw: r.raw})
			continue
		}
		rec := buildRecordFor(c.spec, r.item, c.partition(), off, r.fields, now)
		if rec.EventID == nil {
			rec.EventID = sp(c.partition() + ":row:" + off)
		}
		pg.Records = append(pg.Records, rec)
	}
	return pg, nil
}

func (c *fileConnector) Close() error { return nil }

func (c *fileConnector) parseCSV(b []byte) error {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	r := csv.NewReader(bytes.NewReader(b))
	r.FieldsPerRecord = -1
	r.ReuseRecord = false
	header, err := r.Read()
	if err != nil {
		return fmt.Errorf("csv header: %w", err)
	}
	if len(header) > maxColumns(c.spec) {
		return fmt.Errorf("too many columns (%d)", len(header))
	}
	seen := map[string]bool{}
	for i, h := range header {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] || !utf8.ValidString(h) {
			return fmt.Errorf("invalid or duplicate header %q at column %d", h, i+1)
		}
		seen[h] = true
		header[i] = h
	}
	c.cols = append([]string(nil), header...)
	for {
		line, _ := r.FieldPos(0)
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		raw := []byte(fmt.Sprintf("line:%d:%q", line, rec))
		if err != nil {
			var pe *csv.ParseError
			if !errors.As(err, &pe) {
				return err
			}
			if err := c.push(row{reject: "malformed_csv_row", raw: []byte(err.Error())}); err != nil {
				return err
			}
			continue
		}
		if len(rec) != len(header) {
			if err := c.push(row{reject: "column_count_mismatch", raw: raw}); err != nil {
				return err
			}
			continue
		}
		bad := false
		f := map[string]*string{}
		for i, v := range rec {
			if !utf8.ValidString(v) {
				bad = true
				break
			}
			s := v
			f[header[i]] = &s
		}
		if bad {
			if err := c.push(row{reject: "invalid_utf8", raw: raw}); err != nil {
				return err
			}
			continue
		}
		if err := c.push(row{fields: f, raw: raw}); err != nil {
			return err
		}
	}
	return nil
}

// flatten turns nested JSON into dotted keys, preserving number text exactly (no floats).
func flatten(prefix string, v any, out map[string]*string) {
	switch t := v.(type) {
	case map[string]any:
		for k, vv := range t {
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			flatten(key, vv, out)
		}
	case []any:
		b, _ := json.Marshal(t)
		s := string(b)
		out[prefix] = &s
	case nil:
		out[prefix] = nil
	case json.Number:
		s := t.String()
		out[prefix] = &s
	case bool:
		s := strconv.FormatBool(t)
		out[prefix] = &s
	case string:
		s := t
		out[prefix] = &s
	}
}

func (c *fileConnector) parseJSON(b []byte) error {
	trim := bytes.TrimSpace(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
	colset := map[string]bool{}
	add := func(raw []byte) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return c.push(row{reject: "malformed_json", raw: raw})
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return c.push(row{reject: "not_an_object", raw: raw})
		}
		f := map[string]*string{}
		flatten("", obj, f)
		if len(f) > maxColumns(c.spec) {
			return c.push(row{reject: "too_many_fields", raw: raw})
		}
		for k := range f {
			colset[k] = true
		}
		return c.push(row{fields: f, raw: raw})
	}
	if c.spec.Adapter == "json-v1" && len(trim) > 0 && trim[0] == '[' {
		var arr []json.RawMessage
		if err := json.Unmarshal(trim, &arr); err != nil {
			return fmt.Errorf("malformed JSON array: %w", err)
		}
		for _, raw := range arr {
			if err := add(raw); err != nil {
				return err
			}
		}
	} else {
		for _, line := range bytes.Split(trim, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			if err := add(bytes.TrimSpace(line)); err != nil {
				return err
			}
		}
	}
	for k := range colset {
		c.cols = append(c.cols, k)
	}
	sort.Strings(c.cols)
	return nil
}

// parseXLSX reads cached cell values only. Macro-enabled workbooks are refused, formulas are
// never evaluated (rows with formula cells are quarantined), and archive expansion is bounded.
func (c *fileConnector) parseXLSX(b []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return fmt.Errorf("not a valid xlsx archive")
	}
	var total uint64
	for _, f := range zr.File {
		if strings.Contains(strings.ToLower(f.Name), "vbaproject") {
			return errors.New("macro-enabled workbook refused")
		}
		total += f.UncompressedSize64
		if f.CompressedSize64 > 0 && f.UncompressedSize64/f.CompressedSize64 > 200 {
			return errors.New("suspicious compression ratio (zip bomb guard)")
		}
	}
	if total > uint64(maxBytes(c.spec))*4 {
		return errors.New("expanded workbook too large")
	}
	x, err := excelize.OpenReader(bytes.NewReader(b), excelize.Options{UnzipSizeLimit: maxBytes(c.spec) * 4, UnzipXMLSizeLimit: maxBytes(c.spec)})
	if err != nil {
		return fmt.Errorf("xlsx: %w", err)
	}
	defer x.Close()
	// Every approved sheet is read, in scope order (default: the first sheet); each row keeps
	// its sheet so scope.entityTypeMap can route it to an entity type.
	sheets := c.spec.Scope.Tables
	if len(sheets) == 0 {
		sheets = []string{x.GetSheetName(0)}
	}
	colset := map[string]bool{}
	for _, sheet := range sheets {
		if err := c.parseSheet(x, sheet, colset); err != nil {
			return err
		}
	}
	return nil
}

func (c *fileConnector) parseSheet(x *excelize.File, sheet string, colset map[string]bool) error {
	rows, err := x.GetRows(sheet, excelize.Options{RawCellValue: true})
	if err != nil {
		return fmt.Errorf("sheet %q: %w", sheet, err)
	}
	if len(rows) == 0 {
		return fmt.Errorf("empty sheet %q", sheet)
	}
	header := rows[0]
	if len(header) > maxColumns(c.spec) {
		return errors.New("too many columns")
	}
	for _, h := range header {
		if !colset[h] {
			colset[h] = true
			c.cols = append(c.cols, h)
		}
	}
	for ri, r := range rows[1:] {
		f := map[string]*string{}
		reject := ""
		for ci, h := range header {
			cell, _ := excelize.CoordinatesToCellName(ci+1, ri+2)
			if fm, _ := x.GetCellFormula(sheet, cell); fm != "" {
				reject = "formula_cell"
				break
			}
			if ci < len(r) {
				s := r[ci]
				f[h] = &s
			} else {
				f[h] = nil
			}
		}
		raw := []byte(fmt.Sprintf("%s!row%d:%q", sheet, ri+2, r))
		if reject != "" {
			if err := c.push(row{reject: reject, raw: raw, item: sheet}); err != nil {
				return err
			}
			continue
		}
		if err := c.push(row{fields: f, raw: raw, item: sheet}); err != nil {
			return err
		}
	}
	return nil
}

// parseOTLP imports an OTel trace JSON export; each span becomes an OBSERVE record with
// explicit trace/span/parent links and its attributes as fields.
func (c *fileConnector) parseOTLP(b []byte) error {
	var doc struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID           string `json:"traceId"`
					SpanID            string `json:"spanId"`
					ParentSpanID      string `json:"parentSpanId"`
					Name              string `json:"name"`
					StartTimeUnixNano string `json:"startTimeUnixNano"`
					Attributes        []struct {
						Key   string         `json:"key"`
						Value map[string]any `json:"value"`
					} `json:"attributes"`
					Status struct {
						Code any `json:"code"`
					} `json:"status"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("otlp json: %w", err)
	}
	colset := map[string]bool{}
	for _, rs := range doc.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				f := map[string]*string{}
				set := func(k, v string) { vv := v; f[k] = &vv; colset[k] = true }
				set("span.name", s.Name)
				set("trace_id", s.TraceID)
				set("span_id", s.SpanID)
				if s.ParentSpanID != "" {
					set("parent_span_id", s.ParentSpanID)
				}
				if s.StartTimeUnixNano != "" {
					if ns, err := strconv.ParseInt(s.StartTimeUnixNano, 10, 64); err == nil {
						set("start_time", unixNanoRFC3339(ns))
					}
				}
				if s.Status.Code != nil {
					set("status", fmt.Sprint(s.Status.Code))
				}
				for _, a := range s.Attributes {
					for _, v := range a.Value {
						set(a.Key, fmt.Sprint(v))
					}
				}
				if err := c.push(row{fields: f}); err != nil {
					return err
				}
			}
		}
	}
	for k := range colset {
		c.cols = append(c.cols, k)
	}
	sort.Strings(c.cols)
	if c.spec.EventID.Field == "" {
		c.spec.EventID.Field = "span_id"
	}
	if c.spec.EventID.TraceField == "" {
		c.spec.EventID.TraceField = "trace_id"
	}
	if c.spec.EventID.SpanField == "" {
		c.spec.EventID.SpanField = "span_id"
	}
	if c.spec.EventID.ParentSpanField == "" {
		c.spec.EventID.ParentSpanField = "parent_span_id"
	}
	if c.spec.Time.EventTimeField == "" {
		c.spec.Time.EventTimeField = "start_time"
	}
	if c.spec.EventID.OpField == "" {
		for i := range c.rows {
			c.rows[i].fields["_op"] = sp("OBSERVE")
		}
		c.spec.EventID.OpField = "_op"
	}
	return nil
}
