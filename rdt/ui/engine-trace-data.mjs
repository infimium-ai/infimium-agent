export function traceRows(run, now = Date.now()) {
  const spans = [...(run?.spans ?? [])].sort((a,b)=>a.started_at-b.started_at);
  const byId = new Map(spans.map(span=>[span.id,span])), seen = new Set(), result = [];
  const visit = (span,depth) => {
    if(seen.has(span.id))return;
    seen.add(span.id);
    result.push({...span,depth:Math.min(depth,8),start:Math.max(0,span.started_at-run.started_at),end:Math.max(0,(span.finished_at??now)-run.started_at)});
    spans.filter(child=>child.parent_id===span.id).forEach(child=>visit(child,depth+1));
  };
  spans.filter(span=>!span.parent_id || !byId.has(span.parent_id)).forEach(span=>visit(span,0));
  spans.forEach(span=>visit(span,0));
  return result;
}

export function traceResult(span) {
  const metrics=span.metrics??{};
  if(span.state==='running')return 'Running';
  if(span.state==='failed')return metrics.httpStatus ? `HTTP ${metrics.httpStatus}` : 'Failed';
  if(span.state==='interrupted')return 'Interrupted';
  if(Number.isInteger(metrics.inputTokens) && Number.isInteger(metrics.outputTokens))return `${metrics.inputTokens.toLocaleString('en-US')} in / ${metrics.outputTokens.toLocaleString('en-US')} out`;
  if(Number.isFinite(metrics.queueWaitMs))return `${(metrics.queueWaitMs/1000).toFixed(1)}s queue`;
  return metrics.httpStatus ? `HTTP ${metrics.httpStatus}` : 'Completed';
}

export function traceTokens(run) {
  const calls=(run?.spans??[]).filter(span=>span.kind==='model' && span.label.startsWith('model.') && span.state==='completed');
  return {input:calls.reduce((sum,span)=>sum+(span.metrics?.inputTokens??0),0),output:calls.reduce((sum,span)=>sum+(span.metrics?.outputTokens??0),0),known:calls.length>0 && calls.every(span=>Number.isInteger(span.metrics?.inputTokens)&&Number.isInteger(span.metrics?.outputTokens))};
}
