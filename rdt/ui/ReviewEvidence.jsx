import React from 'react';

export function ReviewEvidence({ evidence }) {
  let value;
  try { value=JSON.parse(evidence); } catch {}
  if (!value || typeof value.reasoning!=='string' || typeof value.invariant!=='string') return <blockquote>{evidence}</blockquote>;
  const findings=Array.isArray(value.findings)?value.findings.filter(item=>item&&['description','path','remediation','severity'].every(key=>typeof item[key]==='string')):[];
  const references=Array.isArray(value.references)?value.references.filter(item=>item&&typeof item.path==='string'&&typeof item.quote==='string'&&Number.isInteger(item.lineStart)):[];
  const limitations=[...new Set([...(Array.isArray(value.validationProblems)?value.validationProblems:[]),...(Array.isArray(value.limitations)?value.limitations:[])].filter(item=>typeof item==='string'))];
  return <div className="review-evidence">
    <p><strong>Invariant</strong> {value.invariant}</p>
    <p>{value.reasoning}</p>
    {typeof value.applicability?.rationale==='string'&&<p className="muted">{value.applicability.rationale}</p>}
    {findings.map((finding,index)=><div className="review-finding" key={index}>
      <strong className={`severity severity-${finding.severity}`}>{finding.severity}</strong> <code>{finding.path}{Number.isInteger(finding.line)?`:${finding.line}`:''}</code>
      <p>{finding.description}</p>
      {typeof finding.trigger==='string'&&<p><strong>Trigger</strong> {finding.trigger}</p>}
      {typeof finding.impact==='string'&&<p><strong>Impact</strong> {finding.impact}</p>}
      <p><strong>Suggested fix</strong> {finding.remediation}</p>
    </div>)}
    {references.length>0&&<details><summary>Source citations ({references.length})</summary>{references.map((ref,index)=><div className="review-citation" key={index}><code>{ref.path}:{ref.lineStart}</code><pre>{ref.quote}</pre></div>)}</details>}
    {limitations.length>0&&<details className="review-limitations" open><summary>Evidence limitations ({limitations.length})</summary><ul>{limitations.map((item,index)=><li key={index}>{item}</li>)}</ul></details>}
  </div>;
}
