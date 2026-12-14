import React from 'react';

export function SnapshotDetails({ snapshot }) {
  if (!snapshot) return null;
  const coverage = snapshot.coverage ?? {};
  const limitations = [...(coverage.limitations ?? []), ...(coverage.exclusions ?? [])];
  return <details className="design-copy">
    <summary>Planning snapshot · {coverage.files ?? 'Unknown'} files · {coverage.symbols ?? 'Unknown'} symbols</summary>
    <p className="muted">Captured {snapshot.createdAt ? new Date(snapshot.createdAt).toLocaleString() : 'Unknown'} · {snapshot.refresh ? `${snapshot.refresh.parsedFiles ?? 'Unknown'} parsed · ${snapshot.refresh.reusedFiles ?? 'Unknown'} reused` : 'Refresh metrics unavailable for this saved snapshot'}</p>
    <code>{snapshot.id?.slice(0, 16) ?? 'Snapshot ID unavailable'}</code>
    {limitations.length > 0 && <details className="warnings"><summary>Index evidence limitations</summary>{limitations.map((row, i) => <p key={i}>{row.path}: {row.reason}</p>)}</details>}
  </details>;
}
