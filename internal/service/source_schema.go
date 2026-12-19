package service

import (
	"fmt"
	"sort"
	"strings"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
)

// validateEntityTypesAndFormat adds the static checks of entity type routing, file encoding
// and schema history options to a SourceSpec validation (SF-FR-02, SF-FR-03, SF-FR-10).
//
// Every record must map to a declared entity type deterministically: with one key type that
// type is used; with several, scope.entityType names the type of every record, and/or
// scope.entityTypeMap maps each table (SQL, XLSX sheet), topic (Debezium, Kafka) or entity set
// (REST, OData) of the scope to one. An unmapped item without scope.entityType is refused.
func validateEntityTypesAndFormat(spec domain.SourceSpec, errs map[string]string) {
	if et := spec.Scope.EntityType; et != "" {
		if _, ok := spec.Keys[et]; !ok {
			errs["scope.entityType"] = fmt.Sprintf("entity type %q is not declared in keys", et)
		}
	}
	kind, items := sources.RoutingScope(spec)
	if len(spec.Scope.EntityTypeMap) > 0 {
		inScope := map[string]bool{}
		for _, it := range items {
			inScope[it] = true
		}
		var problems []string
		if kind == "" {
			problems = append(problems, "adapter "+spec.Adapter+" has no tables, topics or entity sets to map; use scope.entityType")
		}
		names := make([]string, 0, len(spec.Scope.EntityTypeMap))
		for it := range spec.Scope.EntityTypeMap {
			names = append(names, it)
		}
		sort.Strings(names)
		for _, it := range names {
			et := spec.Scope.EntityTypeMap[it]
			if kind != "" && !inScope[it] {
				problems = append(problems, fmt.Sprintf("%q is not in scope.%s", it, kind))
			}
			if _, ok := spec.Keys[et]; !ok {
				problems = append(problems, fmt.Sprintf("%q maps to entity type %q, which is not declared in keys", it, et))
			}
		}
		if spec.Scope.EntityType == "" {
			for _, it := range items {
				if _, ok := spec.Scope.EntityTypeMap[it]; !ok {
					problems = append(problems, fmt.Sprintf("%q has no entity type (map it or set scope.entityType)", it))
				}
			}
		}
		if len(problems) > 0 {
			errs["scope.entityTypeMap"] = strings.Join(problems, "; ")
		}
	} else if spec.Scope.EntityType == "" && len(spec.Keys) > 1 {
		hint := "set scope.entityType"
		if kind != "" {
			hint += " or map each of scope." + kind + " in scope.entityTypeMap"
		}
		errs["scope.entityType"] = "keys declare several entity types: " + hint + " so every record has a declared entity type"
	}
	switch strings.ToLower(spec.Format.Encoding) {
	case "", "utf-8", "utf8", "windows-1251", "cp1251", "latin1", "iso-8859-1":
	default:
		errs["format.encoding"] = "utf-8|windows-1251|latin1"
	}
	if spec.Format.Encoding != "" && spec.Adapter != "csv-v1" {
		errs["format.encoding"] = "a declared encoding applies to csv-v1 sources (JSON is UTF-8 by definition, XLSX stores Unicode)"
	}
	switch spec.SchemaCompatibility {
	case "", "backward", "full", "none":
	default:
		errs["schemaCompatibility"] = "backward|full|none"
	}
	if f := spec.SchemaVersionField; f != "" {
		if _, declared := spec.Fields[f]; declared {
			errs["schemaVersionField"] = fmt.Sprintf("%q is record metadata (the schema version), not a declared field", f)
		}
	}
	if spec.Limits.MaxRows < 0 || spec.Limits.MaxBytes < 0 || spec.Limits.MaxColumns < 0 {
		errs["limits"] = "limits must be >= 0"
	}
}
