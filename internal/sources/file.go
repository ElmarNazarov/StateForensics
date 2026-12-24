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
	"unicode"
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
	line   int    // 1-based source line of a text row (0: not line-addressed)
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
			// A quarantined text row is located by its source line, which is what an operator
			// needs to find it in the file; Index still carries its ordinal.
			pos := off
			if r.line > 0 {
				pos = "line:" + strconv.Itoa(r.line)
			}
			pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: r.reject, RawDigest: digest(r.raw), Partition: c.partition(), Offset: pos, Raw: r.raw})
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
		start := r.InputOffset()
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		raw := rawRow(b[start:r.InputOffset()])
		if err != nil {
			var pe *csv.ParseError
			if !errors.As(err, &pe) {
				return err
			}
			if err := c.push(row{reject: "malformed_csv_row", raw: raw, line: pe.StartLine}); err != nil {
				return err
			}
			continue
		}
		line, _ := r.FieldPos(0) // a successful Read always returns at least one field
		reject := ""
		switch {
		case len(rec) != len(header):
			reject = "column_count_mismatch"
		case !allValidUTF8(rec):
			reject = "invalid_utf8"
		case anyFormulaLike(rec):
			reject = "formula_like_cell"
		}
		if reject != "" {
			if err := c.push(row{reject: reject, raw: raw, line: line}); err != nil {
				return err
			}
			continue
		}
		f := make(map[string]*string, len(rec))
		for i, v := range rec {
			s := v
			f[header[i]] = &s
		}
		if err := c.push(row{fields: f, raw: raw, line: line}); err != nil {
			return err
		}
	}
	return nil
}

// rawRow is the input of one CSV record without its line terminator.
func rawRow(b []byte) []byte {
	b = bytes.TrimSuffix(b, []byte("\n"))
	b = bytes.TrimSuffix(b, []byte("\r"))
	return append([]byte(nil), b...)
}

func allValidUTF8(rec []string) bool {
	for _, v := range rec {
		if !utf8.ValidString(v) {
			return false
		}
	}
	return true
}

func anyFormulaLike(rec []string) bool {
	for _, v := range rec {
		if formulaLike(v) {
			return true
		}
	}
	return false
}

// formulaLike reports whether a text cell would be interpreted as a formula when the data
// is opened in a spreadsheet (CSV/formula injection, SF-T-03). After leading whitespace:
//   - a cell starting with '=' or '@' is formula-like;
//   - a cell starting with '+' or '-' is formula-like when the sign is followed by a letter
//     (+A1, -SUM(1)) or the cell contains '(' or '!' (a function call or a sheet/DDE
//     reference such as "-2+3+cmd|'!A1").
//
// Signed numbers and phone numbers ("-5", "-12.50", "+7 999 123 45 67") and values with an
// operator inside ("a-b", "x=y") stay ordinary text.
func formulaLike(v string) bool {
	s := strings.TrimLeft(v, " \t\r\n")
	if s == "" {
		return false
	}
	switch s[0] {
	case '=', '@':
		return true
	case '+', '-':
		next, _ := utf8.DecodeRuneInString(s[1:])
		return unicode.IsLetter(next) || strings.ContainsAny(s, "(!")
	}
	return false
}

// parseJSON reads a JSON Lines file, or a JSON array document for json-v1. Each record is
// decoded strictly (decodeStrict): a line holding two values, invalid UTF-8, a duplicate key
// or a dotted-name collision quarantines that record with its raw bytes instead of being
// dropped, repaired or overwritten. A malformed array document (including trailing data
// after the array) fails the whole file.
func (c *fileConnector) parseJSON(b []byte) error {
	body := bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	trim := bytes.TrimSpace(body)
	colset := map[string]bool{}
	add := func(raw []byte, line int) error {
		raw = append([]byte(nil), raw...)
		v, err := decodeStrict(raw)
		if err != nil {
			return c.push(row{reject: jsonRejectReason(raw, err), raw: raw, line: line})
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return c.push(row{reject: "not_an_object", raw: raw, line: line})
		}
		f, err := flattenStrict(obj)
		if err != nil {
			return c.push(row{reject: "field_name_collision", raw: raw, line: line})
		}
		if len(f) > maxColumns(c.spec) {
			return c.push(row{reject: "too_many_fields", raw: raw, line: line})
		}
		for k := range f {
			colset[k] = true
		}
		return c.push(row{fields: f, raw: raw, line: line})
	}
	if c.spec.Adapter == "json-v1" && len(trim) > 0 && trim[0] == '[' {
		// json.Unmarshal refuses syntax errors and any data after the array; the elements
		// keep their raw bytes so each is then decoded strictly on its own.
		var arr []json.RawMessage
		if err := json.Unmarshal(trim, &arr); err != nil {
			return fmt.Errorf("malformed JSON array: %w", err)
		}
		for _, raw := range arr {
			if err := add(raw, 0); err != nil {
				return err
			}
		}
	} else {
		for i, line := range bytes.Split(body, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			if err := add(line, i+1); err != nil {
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

// jsonRejectReason maps a strict-decoding failure to a quarantine reason code.
func jsonRejectReason(raw []byte, err error) string {
	msg := err.Error()
	switch {
	case !utf8.Valid(raw):
		return "invalid_utf8"
	case strings.HasPrefix(msg, "duplicate JSON key"):
		return "duplicate_json_key"
	case strings.HasPrefix(msg, "trailing data"):
		return "trailing_json_data"
	}
	return "malformed_json"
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
	// Header rules are those of CSV: names are trimmed and must be non-empty, valid UTF-8
	// and unique within the sheet.
	seen := map[string]bool{}
	for i, h := range header {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] || !utf8.ValidString(h) {
			return fmt.Errorf("sheet %q: invalid or duplicate header %q at column %d", sheet, h, i+1)
		}
		seen[h] = true
		header[i] = h
	}
	for _, h := range header {
		if !colset[h] {
			colset[h] = true
			c.cols = append(c.cols, h)
		}
	}
	width := sheetWidth(x, sheet, rows)
	if width > maxColumns(c.spec) {
		return fmt.Errorf("sheet %q: too many columns in use (%d)", sheet, width)
	}
	for ri, r := range rows[1:] {
		rowNum := ri + 2
		reject := ""
		// Formulas are looked for across the whole used width of the sheet, so a formula
		// cell beyond the header (or one without a cached value) is never missed.
		for ci := 0; ci < width; ci++ {
			cell, _ := excelize.CoordinatesToCellName(ci+1, rowNum)
			if fm, _ := x.GetCellFormula(sheet, cell); fm != "" {
				reject = "formula_cell"
				break
			}
		}
		if reject == "" {
			for _, v := range r[min(len(r), len(header)):] {
				if v != "" {
					reject = "column_count_mismatch" // a value without a column is never dropped
					break
				}
			}
		}
		raw := []byte(fmt.Sprintf("%s!row%d:%q", sheet, rowNum, r))
		if reject != "" {
			if err := c.push(row{reject: reject, raw: raw, item: sheet}); err != nil {
				return err
			}
			continue
		}
		f := make(map[string]*string, len(header))
		for ci, h := range header {
			if ci < len(r) {
				s := r[ci]
				f[h] = &s
			} else {
				f[h] = nil
			}
		}
		if err := c.push(row{fields: f, raw: raw, item: sheet}); err != nil {
			return err
		}
	}
	return nil
}

// sheetWidth is the number of columns in use: the widest row read, or the declared sheet
// dimension when that is wider (cells such as formulas without a cached value).
func sheetWidth(x *excelize.File, sheet string, rows [][]string) int {
	w := 0
	for _, r := range rows {
		w = max(w, len(r))
	}
	if dim, err := x.GetSheetDimension(sheet); err == nil {
		if _, last, ok := strings.Cut(dim, ":"); ok {
			if col, _, err := excelize.CellNameToCoordinates(last); err == nil {
				w = max(w, col)
			}
		}
	}
	return w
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
	// Strict validation first: a second document, a duplicate key or invalid UTF-8 would
	// otherwise be dropped, overwritten or replaced silently by the struct decoder.
	if _, err := decodeStrict(b); err != nil {
		return fmt.Errorf("otlp json: %w", err)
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
				// An attribute never overwrites a span field or another attribute, and its value
				// must be exactly one typed OTLP value: otherwise the span is quarantined.
				reject := ""
				for _, a := range s.Attributes {
					if _, dup := f[a.Key]; dup || len(a.Value) != 1 {
						reject = "otlp_attribute_conflict"
						break
					}
					for _, v := range a.Value {
						set(a.Key, fmt.Sprint(v))
					}
				}
				if reject != "" {
					raw, _ := json.Marshal(s)
					if err := c.push(row{reject: reject, raw: raw}); err != nil {
						return err
					}
					continue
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
			if c.rows[i].fields != nil {
				c.rows[i].fields["_op"] = sp("OBSERVE")
			}
		}
		c.spec.EventID.OpField = "_op"
	}
	return nil
}
