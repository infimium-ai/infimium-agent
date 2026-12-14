export function generationStatus(job) {
  const error = job?.error ?? '';
  const formatError = /Planning contract failed.*(?:Required|Expected .*received|Unrecognized key)/i.test(error);
  const taskInvalid=job?.category==='task-decomposition-invalid'||/Task decomposition or compilation failed/.test(error);
  const runtimeInterrupted=job?.category==='runtime-interrupted';
  const timedOut=!runtimeInterrupted&&/aborted due to timeout|timed out|time budget exhausted|wall-clock budget exhausted/i.test(error);
  const validationBlocked = !formatError && !taskInvalid && !timedOut && /Planning (?:quality review|contract) (?:blocked|failed)/.test(error);
  const seconds = job?.created_at ? Math.max(0, Math.floor(((job.finished_at ?? Date.now()) - job.created_at) / 1000)) : null;
  const reviewInvalid=job?.category==='review-invalid'||/Reviewer output remained invalid|Review retry cannot discard/.test(error);
  const needsEvidence=job?.category==='needs-evidence'||/Review remains inconclusive after bounded source retrieval/.test(error);
  const clarificationRequired=job?.category==='clarification-required';
  return { formatError, validationBlocked,reviewInvalid,needsEvidence,taskInvalid,timedOut,runtimeInterrupted,clarificationRequired, elapsed: seconds === null ? null : `${Math.floor(seconds / 60)}m ${seconds % 60}s` };
}
