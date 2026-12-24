// Shapes returned by the /v1 API that several screens share.

export interface FindingRec {
  id: string;
  category: string;
  logical_id: string;
  rule_id: string;
  rule_version: number;
  severity: string;
  revision: number;
  reconciliation_id: string;
  review?: string;
  reviewed_by?: string;
  finding: {
    expected?: unknown;
    actual?: unknown;
    reason?: string;
    authority?: string;
    cutoff?: string;
    unknowns?: { kind?: string; source?: string; field?: string; detail?: string }[];
    evidence?: { source: string; event_id?: string; partition?: string; offset?: string; digest: string }[];
  };
}
