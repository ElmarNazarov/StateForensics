// Command 1c-odata-mock serves a synthetic, read-only OData v3 feed shaped like a 1C:Enterprise
// standard.odata publication (verbose JSON "d.results" with "__next" paging). Data is fake.
// It rejects anything but GET and records nothing. With MOCK_TOKEN set it also requires
// "Authorization: Bearer $MOCK_TOKEN"; with MOCK_BASIC=user:password it accepts HTTP Basic
// credentials instead (the usual 1C publication setup).
//
// Paging is server-driven, as in OData: the page size comes from "Prefer: odata.maxpagesize"
// (default 2, to exercise pagination) and "__next" carries a $skiptoken. $top limits the
// total number of rows, as the OData standard defines it.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
)

type row struct {
	RefKey     string `json:"Ref_Key"`
	Number     string `json:"Number"`
	LineNumber string `json:"LineNumber"`
	Quantity   string `json:"Количество"`
	Posted     bool   `json:"Posted"`
	Date       string `json:"Date"`
}

var rows = []row{
	{"5f1c2d00-0000-4000-8000-000000000001", "ЗК-000101", "1", "15", true, "2026-12-19T07:30:00"},
	{"5f1c2d00-0000-4000-8000-000000000002", "ЗК-000102", "1", "3", true, "2026-12-19T07:40:00"},
	{"5f1c2d00-0000-4000-8000-000000000003", "ЗК-000103", "1", "8", true, "2026-12-19T07:50:00"},
	{"5f1c2d00-0000-4000-8000-000000000004", "ЗК-000104", "1", "1", false, "2026-12-19T07:55:00"},
}

func main() {
	addr := os.Getenv("MOCK_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8098"
	}
	const set = "/odata/standard.odata/Document_ЗаказКлиента_Товары"
	token, basic := os.Getenv("MOCK_TOKEN"), os.Getenv("MOCK_BASIC")
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "read-only mock", http.StatusMethodNotAllowed)
			return
		}
		if token != "" || basic != "" {
			user, pass, isBasic := r.BasicAuth()
			okBearer := token != "" && r.Header.Get("Authorization") == "Bearer "+token
			okBasic := basic != "" && isBasic && user+":"+pass == basic
			if !okBearer && !okBasic {
				w.Header().Set("WWW-Authenticate", `Basic realm="1c"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		if r.URL.Path != set {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		size := 2 // small pages to exercise pagination
		for _, part := range strings.Split(r.Header.Get("Prefer"), ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(part), "odata.maxpagesize="); ok {
				if n, err := strconv.Atoi(v); err == nil && n > 0 && n < size {
					size = n
				}
			}
		}
		total := len(rows)
		if top, err := strconv.Atoi(q.Get("$top")); err == nil && top >= 0 && top < total {
			total = top
		}
		skip, _ := strconv.Atoi(q.Get("$skiptoken"))
		skip = min(max(skip, 0), total)
		end := min(skip+size, total)
		page := map[string]any{"results": rows[skip:end]}
		if end < total {
			next := fmt.Sprintf("http://%s%s?$skiptoken=%d", r.Host, set, end)
			if q.Has("$top") {
				next += "&$top=" + q.Get("$top")
			}
			page["__next"] = next
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"d": page})
	})
	log.Printf("1C OData mock on http://%s%s", addr, set)
	log.Fatal(http.ListenAndServe(addr, nil))
}
