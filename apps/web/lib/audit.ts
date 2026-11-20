// Audit hash-chain check for a project view. The chain is global: every audit event links
// to the previous event of any project (or _global). A project-filtered list therefore
// skips entries, and a link can only be checked where the sequence is contiguous.

export interface ChainEntry {
  seq: number;
  hash: string;
  prev_hash: string;
}

export interface ChainCheck {
  /** seq of entries whose prev_hash does not match the globally preceding entry: a real break */
  broken: Set<number>;
  /** seq of entries whose predecessor is not in this view: the link is not verifiable here */
  unverifiable: Set<number>;
}

/** items must be in ascending seq order (as the API returns them). */
export function chainCheck(items: ChainEntry[]): ChainCheck {
  const broken = new Set<number>();
  const unverifiable = new Set<number>();
  items.forEach((e, i) => {
    if (i === 0) return;
    const prev = items[i - 1];
    if (e.seq !== prev.seq + 1) unverifiable.add(e.seq);
    else if (e.prev_hash !== prev.hash) broken.add(e.seq);
  });
  return { broken, unverifiable };
}
