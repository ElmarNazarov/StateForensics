// Field mapping of a RuleSpec, flattened for review: for every entity type and source, which
// source field feeds which canonical field. Key fields that a source does not rename map to
// the same name and are listed too, so a reviewer sees how the keys line up across sources.

export interface MappingRow {
  entityType: string;
  source: string;
  sourceEntityType: string;
  canonical: string;
  sourceField: string;
  key: boolean;
  sameName: boolean;
}

interface EntityDoc {
  key?: string[];
  sources?: Record<string, { entityType?: string; fieldMap?: Record<string, string> }>;
}

export function mappingRows(spec: unknown): MappingRow[] {
  const types = (spec as { entityTypes?: Record<string, EntityDoc> } | null)?.entityTypes;
  if (!types || typeof types !== "object") return [];
  const rows: MappingRow[] = [];
  for (const [entityType, et] of Object.entries(types)) {
    const keys = et.key ?? [];
    for (const [source, s] of Object.entries(et.sources ?? {})) {
      const fm = s.fieldMap ?? {};
      const base = { entityType, source, sourceEntityType: s.entityType ?? entityType };
      for (const k of keys) {
        if (!(k in fm)) rows.push({ ...base, canonical: k, sourceField: k, key: true, sameName: true });
      }
      for (const [canonical, sourceField] of Object.entries(fm)) {
        rows.push({ ...base, canonical, sourceField, key: keys.includes(canonical), sameName: canonical === sourceField });
      }
    }
  }
  return rows;
}
