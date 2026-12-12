// Command 1c-odata-mock serves a synthetic, read-only OData v3 feed shaped like a 1C:Enterprise
// standard.odata publication (verbose JSON "d.results" with "__next" paging). Data is fake.
// It rejects anything but GET and records nothing. With MOCK_TOKEN set it also requires
// "Authorization: Bearer $MOCK_TOKEN", like a 1C publication behind basic/bearer auth.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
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
	token := os.Getenv("MOCK_TOKEN")
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "read-only mock", http.StatusMethodNotAllowed)
			return
		}
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != set {
			http.NotFound(w, r)
			return
		}
		top, _ := strconv.Atoi(r.URL.Query().Get("$top"))
		skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
		if top <= 0 || top > 2 {
			top = 2 // small pages to exercise pagination
		}
		end := min(skip+top, len(rows))
		page := map[string]any{"results": rows[skip:end]}
		if end < len(rows) {
			page["__next"] = fmt.Sprintf("http://%s%s?$top=%d&$skip=%d", r.Host, set, top, end)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"d": page})
	})
	log.Printf("1C OData mock on http://%s%s", addr, set)
	log.Fatal(http.ListenAndServe(addr, nil))
}
