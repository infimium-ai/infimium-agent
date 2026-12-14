import React, { useEffect, useState, useRef } from 'react';
import { createRoot } from 'react-dom/client';
import { ArrowRight, Check, ChevronDown, ChevronRight, Circle, Copy, FileCode2, PencilLine, MessageSquarePlus, LockKeyhole, Plus, RefreshCw, Trash2 } from 'lucide-react';
import logo from './assets/infimium-logo.png';
import './style.css';
import './editor.css';
import {AgentTrace} from './AgentTrace.jsx';
import {LockedSection,accessMessage} from './LockedSection.jsx';
import { ArchitectureDiagram } from './ArchitectureDiagram.jsx';
import { RequestEditor } from './RequestEditor.jsx';
import { roadmapTitle } from './roadmap-title.mjs';
import { PremiumApp } from './PremiumApp.jsx';
import {PromptPreview} from './PromptPreview.jsx';
import { SnapshotDetails } from './SnapshotDetails.jsx';
import { generationStatus } from './generation-status.mjs';
import {RequirementsOutline,TasksOutline} from './RdtOutline.jsx';
import {mapContext} from './map-context.mjs';

const initialToken = location.hash.slice(1);
if (initialToken) { sessionStorage.setItem('infimium-private-session', initialToken); history.replaceState(null, '', location.pathname + location.search); }
async function api(route, body) {
  const response = await fetch(`/api/${route}`, { method: body ? 'POST' : 'GET', headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${sessionStorage.getItem('infimium-private-session') ?? ''}` }, body: body ? JSON.stringify(body) : undefined });
  const data = await response.json();
  if (!response.ok) throw new Error(data.error ?? 'Request failed.');
  return data;
}
function App({ projectPath = '', roadmapId, onDeleted }) {
  const [projects, setProjects] = useState([]), [project, setProject] = useState(''), [workspacePath, setWorkspacePath] = useState('');
  const selectedProject = useRef(projectPath), selections = useRef({});
  const projectApi = (route, body) => api(route, { ...body, ...(selectedProject.current ? { project_path: selectedProject.current } : {}) });
  const [status, setStatus] = useState(null), [maps, setMaps] = useState([]), [map, setMap] = useState(null);
  const [tab, setTab] = useState('Tasks'), [goal, setGoal] = useState(''), [error, setError] = useState(''), [busy, setBusy] = useState(false);
  const [handoff, setHandoff] = useState(null), [copied, setCopied] = useState(false);
  const [requestEditing, setRequestEditing] = useState(false);
  const [editing, setEditing] = useState(false), [evidence, setEvidence] = useState('');
  const planEditor = useRef(null);
  useEffect(() => {
    if (!editing) return;
    planEditor.current?.scrollIntoView({ block: 'start', behavior: 'smooth' });
    planEditor.current?.querySelector('textarea')?.focus({ preventScroll: true });
  }, [editing]);
  async function perform(fn) { setBusy(true); setError(''); try { await fn(); return true; } catch (error) { setError(error.message); return false; } finally { setBusy(false); } }
  async function load() {
    const state = await api('status'); setStatus(state);
    setProjects(await api('workspace'));
    if (!selectedProject.current) selectedProject.current = state.project;
    setProject(selectedProject.current);
    const list = await projectApi('map', { action: 'list' }); setMaps(list);
    if (roadmapId) setMap(await projectApi('getmap', { id: roadmapId }));
    else setMap(current => list.find(item => item.id === current?.id) ?? list[0] ?? null);
  }
  async function switchProject(path) {
    if ((editing || requestEditing) && !window.confirm('Discard unsaved editor changes?')) return;
    if (map) selections.current[selectedProject.current] = map.id;
    selectedProject.current = path; setProject(path); setMap(null); setMaps([]); setHandoff(null); setEditing(false); setRequestEditing(false);
    await perform(async () => { const list = await projectApi('map', { action: 'list' }); setMaps(list); setMap(list.find(m => m.id === selections.current[path]) ?? list[0] ?? null); });
  }
  useEffect(() => { perform(load); }, []);
  useEffect(() => { setRequestEditing(false); setEditing(false); setEvidence(''); setHandoff(null); setCopied(false); }, [map?.id]);
  useEffect(() => {
    if (!map?.id || (busy && map.execution?.state !== 'running') || editing || requestEditing) return;
    let cancelled = false; const scope = project;
    const timer = setInterval(async () => {
      try {
        const updated = await projectApi('getmap', { id: map.id });
        if (cancelled || selectedProject.current !== scope) return;
        setMap(current => current?.id === updated.id && current.revision <= updated.revision ? updated : current);
        setMaps(items => items.map(item => item.id === updated.id ? updated : item));
      } catch (error) { if (!cancelled) setError(`Live sync: ${error.message}`); }
    }, 2000);
    return () => { cancelled = true; clearInterval(timer); };
  }, [map?.id, project, busy, map?.execution?.state, editing, requestEditing]);
  async function mutate(action, taskId, extra = {}) {
    if(action==='handoff'){
      if(!window.confirm('Hand off this task and publish a compact roadmap reference to project memory? This does not execute code.'))return;
      extra={...extra,publishMemory:true};
    }
    const updated = await projectApi('map', { action, id: map.id, revision: map.revision, ...(taskId ? { taskId } : {}), ...extra });
    setMap(updated); setMaps(items => items.map(item => item.id === updated.id ? updated : item));
    if (updated.handoff) setHandoff(mapContext(updated,{view:'task',taskId:updated.handoff.task.id}));
    else setHandoff(null);
    setCopied(false);
    return updated;
  }
  async function startGeneration(id = map.id, revision = map.revision) {
    const job = await projectApi('premium/schedule', { action: 'generate', id, revision });
    setMap(current => current?.id === id ? { ...current, generationJob: job } : current);
    return job;
  }
  async function deleteRoadmap() {
    if (!window.confirm('Permanently delete this roadmap and its history? Its published handoff reference will be retracted; project code, index and ordinary memory remain unchanged.')) return;
    await perform(async () => {
      const deleted = await projectApi('map', { action:'delete', id:map.id, revision:map.revision, confirmDelete:true });
      const remaining = maps.filter(item => item.id !== deleted.id);
      setMaps(remaining); setMap(remaining[0] ?? null); setEditing(false); setRequestEditing(false); setHandoff(null);
      delete selections.current[selectedProject.current];
      onDeleted?.();
    });
  }
  const next = map?.tasks.find(task => task.state === 'pending' && task.dependsOn.every(dep => map.tasks.find(item => item.id === dep)?.state === 'reported-complete'));
  const completeCount = map?.tasks.filter(task => task.state === 'reported-complete').length ?? 0;
  const clarificationRequired=map?.generation?.category==='clarification-required';
  const generationFailed = !clarificationRequired&&['failed','interrupted'].includes(map?.generationJob?.state);
  const generationRunning = ['running','queued'].includes(map?.generationJob?.state);
  const { formatError, validationBlocked,reviewInvalid,needsEvidence,taskInvalid,timedOut,runtimeInterrupted, elapsed } = generationStatus({...map?.generationJob,category:map?.generation?.category});
  return <div className="app">
    <header><a className="brand" href="/"><img src={logo} alt="Infimium"/><span>Infimium <strong>Premium</strong></span></a><span className="private"><LockKeyhole size={13}/> Private preview <i/> {status?.mode === 'local-development' ? 'Local development' : 'Licensed access'}</span></header>
    <div className="workspace"><aside><label className="project-label" htmlFor="project-switch">WORKSPACE / PROJECT</label><select id="project-switch" className="project-switch" value={project} disabled={busy} onChange={event => switchProject(event.target.value)}>{[...new Set(projects.map(p => p.workspace))].map(workspace => <optgroup key={workspace} label={workspace.split("/").pop()}>{projects.filter(p => p.workspace === workspace).map(p => <option key={p.project} value={p.project}>{p.name}</option>)}</optgroup>)}</select><details className="workspace-add"><summary>Add workspace or project</summary><form onSubmit={event => { event.preventDefault(); perform(async () => { setProjects(await api("workspace", { path: workspacePath })); setWorkspacePath(""); }); }}><label>Local folder<input value={workspacePath} onChange={event => setWorkspacePath(event.target.value)} required placeholder="/absolute/workspace/path" /></label><button disabled={busy}>Add</button></form></details><div className="aside-heading">Roadmaps<button title="Refresh roadmaps" aria-label="Refresh roadmaps" disabled={busy} onClick={() => perform(load)}><RefreshCw size={14}/></button></div><button className="new-map" disabled={busy} onClick={() => { setMap(null); setGoal(''); setHandoff(null); }}><Plus size={15}/> New roadmap</button><nav>{maps.map(item => <button key={item.id} disabled={busy} className={map?.id === item.id ? 'selected' : ''} onClick={() => { setMap(item); setHandoff(null); }}>{item.title}<small>Revision {item.revision}</small></button>)}</nav><footer><LockKeyhole size={13}/> Stored locally in SQLite</footer></aside>
    <main>{error && <div role="alert" className="error">{error}</div>}
      {!map && roadmapId ? <p className="notice">{error ? 'Roadmap unavailable in this project.' : 'Loading roadmap...'}</p> : !map ? <section className="composer"><span className="eyebrow">NEW ROADMAP</span><h1>What are we building?</h1><form onSubmit={event => { event.preventDefault(); perform(async () => { const created = await projectApi('map', { action: 'create', task: goal }); setMaps(items => [created, ...items]); setMap(created); setTab('Requirements'); }); }}><label htmlFor="goal">Describe your change</label><textarea id="goal" value={goal} maxLength={8000} onChange={event => setGoal(event.target.value)} placeholder="Add notification preferences while preserving device registration…" required minLength={3}/><PromptPreview request={goal} project={project} disabled={busy} onRefined={setGoal}/><button className="primary" disabled={busy || goal.trim().length < 3}>{busy ? 'Generating roadmap...' : 'Create draft'} <ArrowRight size={16}/></button></form></section> : <>
      <div className="map-heading"><div><span className="eyebrow">{map.approved ? 'APPROVED ROADMAP' : 'DRAFT · REVIEW REQUIRED'}</span><h1>{roadmapTitle(map.title)}</h1>{roadmapTitle(map.title)!==map.title&&<details className="original-request"><summary>Full request</summary><p>{map.title}</p></details>}<div className="meta">{map.graph.nodes.length} grounded files <span>·</span> {completeCount}/{map.tasks.length} tasks reported complete <span>·</span> Revision {map.revision}</div></div></div>
      {generationRunning&&map.generationJob.phase&&<p role="status" className="notice">{map.generationJob.phase.replaceAll('-',' ')}{elapsed && ` · ${elapsed} elapsed`}</p>}
      <div className="generation-note" aria-live="polite">{generationRunning ? `Generating roadmap in the background${map.generationJob.created_at ? ` since ${new Date(map.generationJob.created_at).toLocaleTimeString([], { hour:'2-digit', minute:'2-digit' })}` : ''}…` : clarificationRequired ? 'Waiting for your clarification. No product behavior has been guessed.' : generationFailed ? `Generation ${map.generationJob.state}. No plan was accepted.` : map.generation?.mode === 'local-model' ? `Local ${map.generation.model}${map.generation.planningRule ? " + verified Supabase planning rule" : " + evidence validation"} · review required` : `${map.generation?.mode ?? 'Draft'} · ${map.generation?.state ?? 'review required'}`}{map.generation?.error && !generationFailed && !clarificationRequired && <span> · {map.generation.error}</span>}</div>
      {generationFailed && <div className="generation-failure" role="alert"><strong>{runtimeInterrupted?'Local runtime interrupted':reviewInvalid?'Review response invalid':needsEvidence?'More indexed evidence required':taskInvalid?'Task compilation failed':timedOut?'Local generation timed out':formatError ? 'Planner response format failed' : validationBlocked ? 'Plan did not pass validation' : 'Generation stopped'}</strong><p>{runtimeInterrupted?'Your request and snapshot are saved. Keep this machine awake and retry when the local runtime is available. No late plan was accepted; this interruption is not a planning-quality verdict.':reviewInvalid?'Your request and snapshot are saved. The reviewer did not provide valid proof; the roadmap is not approved.':needsEvidence?'Your request is saved. Source retrieval did not resolve the review uncertainty; no missing implementation or successful plan is assumed.':taskInvalid?'Your request and snapshot are saved. Generated actions could not be compiled into a valid task graph; no roadmap was accepted. This is an engine failure, not a request for more product detail.':timedOut?'Your request is saved. Retry plan can reuse validated stages when the project snapshot and model are unchanged. No incomplete plan was accepted, and your request does not need clarification.':formatError ? 'Your request is saved. The planner returned an invalid response format; this does not mean your request needs clarification.' : validationBlocked ? 'The request is saved, but the generated design was not accepted. Inspect the validation findings before retrying.' : 'The request is saved. Check the error before retrying.'}{elapsed && ` Attempt duration: ${elapsed}.`}</p><details><summary>Technical reason</summary><p>{map.generationJob.error ?? 'The job was interrupted. Retry when the local model is available.'}</p></details>{validationBlocked && !reviewInvalid && !needsEvidence && <button className="regenerate" onClick={() => { setEditing(false); setRequestEditing(true); }}>Add clarification</button>}</div>}
      <div className="map-actions">
      {!map.approved && map.tasks.every(task => task.state === 'pending') && <button className="regenerate" disabled={busy} onClick={() => { setEditing(false); setRequestEditing(true); }}><PencilLine size={14}/>Edit request</button>}
      {!map.approved && map.tasks.length > 0 && map.tasks.every(task => task.state === 'pending') && <button className="regenerate" disabled={busy || generationRunning} onClick={() => { if (!map.refined || window.confirm('Replace this unapproved draft with a newly generated plan?')) perform(() => startGeneration()); }}><RefreshCw size={14}/>{generationRunning ? 'Generating…' : generationFailed ? 'Retry generation' : status?.model ? 'Regenerate roadmap' : 'Refresh draft from index'}</button>}
      {!map.approved && map.tasks.length > 0 && map.graph.relevance === 'supported' && map.tasks.every(task => task.state === 'pending') && <button className="regenerate" disabled={busy} onClick={() => { setRequestEditing(false); setEditing(true); }}><PencilLine size={14}/>Edit plan</button>}
      {!map.approved && <button className="regenerate" disabled={busy} title="Copy compact plan context for your connected coding agent" onClick={() => perform(async () => { const latest=await projectApi('getmap',{id:map.id}); await navigator.clipboard.writeText(JSON.stringify(mapContext(latest),null,2)); setCopied(true); })}><Copy size={14}/>{copied ? 'Brief copied' : 'Copy agent brief'}</button>}
      {map.planningIssues?.length > 0 && <div className="error" role="alert">{map.planningIssues.join(' ')}</div>}
      <button className="regenerate" title="Delete roadmap" disabled={busy || map.execution?.state === 'running'} onClick={deleteRoadmap}><Trash2 size={14}/>Delete roadmap</button>
      </div>
      {requestEditing && <RequestEditor key={map.id} map={map} busy={busy} canGenerate={Boolean(status?.model)} cancel={() => setRequestEditing(false)} save={(task, clarification, generate) => perform(async () => { const saved = await mutate('update_request', undefined, { task, clarification }); setRequestEditing(false); if (generate) await startGeneration(saved.id, saved.revision); })}/>}
      {map.clarification && !requestEditing && <details className="clarification-copy"><summary>Your clarification</summary><p>{map.clarification}</p></details>}
      {(map.requestIntent?.outcome||map.graph.brief)&&<div className="clarification-copy"><h2>Understood outcome</h2><p>{map.requestIntent?.outcome??map.graph.brief.summary}</p></div>}
      {map.graph.assumptions?.length > 0 && <details className="assumptions"><summary>Proposed scope and assumptions</summary>{map.graph.assumptions.map(item => <p key={item}>{item}</p>)}</details>}
      {map.graph.questions?.length > 0 && <div className="questions"><h2>Clarification needed</h2>{!map.approved && <button className="regenerate" disabled={busy} onClick={() => { setEditing(false); setRequestEditing(true); }}><MessageSquarePlus size={14}/>Add clarification</button>}{map.graph.questions.map(question => <p key={question}>{question}</p>)}</div>}
      {map.generation?.state === 'awaiting-generation' && !generationFailed && !generationRunning && <p className="notice" role="status">{status?.model ? 'Request captured. Implementation design is awaiting generation.' : 'Request captured. No planning model is connected; the agent brief is available.'}</p>}
      <AgentTrace runs={map.traces??[]}/>
      <div className="tabs-bar"><div role="tablist" aria-label="Change plan views">{['Requirements', 'Design', 'Tasks', 'Security', 'Code Review','Test Suite'].map(name => {const locked=['Security','Code Review','Test Suite'].includes(name);return <button key={name} role="tab" className={locked?'locked-tab':''} aria-selected={tab === name} title={locked?accessMessage:undefined} onClick={() => setTab(name)}>{locked&&<LockKeyhole size={12}/>} {name}</button>;})}</div><button className="primary" disabled={busy || ['running','queued'].includes(map.generationJob?.state) || map.graph.relevance !== 'supported' || (map.tasks.length === 0 && !status?.model) || (map.refined && Boolean(map.planningIssues?.length)) || (map.approved && !next)} onClick={() => !map.tasks.length ? perform(() => startGeneration()) : !map.refined ? setEditing(true) : perform(() => map.approved ? mutate('handoff', next.id) : mutate('approve'))}>{map.approved ? <ArrowRight size={16}/> : <Check size={16}/>} {!map.tasks.length ? ['running','queued'].includes(map.generationJob?.state) ? 'Generating…' : map.generationJob?.state === 'failed' || map.generationJob?.state === 'interrupted' ? 'Retry plan' : 'Generate plan' : !map.refined ? 'Refine draft' : map.approved ? 'Hand off next task' : 'Approve plan'}</button></div>
      {editing && <form ref={planEditor} className="editor" onSubmit={event => { event.preventDefault(); const data = new FormData(event.currentTarget); const plan = { requirements: map.requirements.map(item => ({ ...item, acceptance: String(data.get(item.id)) })), design: { ...map.design, summary: String(data.get('design-summary')), decisions: String(data.get('design-decisions')).split('\n').filter(Boolean), risks: String(data.get('design-risks')).split('\n').filter(Boolean) }, tasks: map.tasks.map(({ id, title, dependsOn, requirements, details }) => ({ id, title: String(data.get(id)), dependsOn, requirements, details: String(data.get(id + '-details')).split('\n').filter(Boolean) })) }; perform(async () => { await mutate('refine', undefined, { plan }); setEditing(false); }); }}><h2>Refine requirements, design and tasks</h2>{map.requirements.map(item => <label key={item.id}>{item.id}: Acceptance criteria<textarea name={item.id} defaultValue={item.acceptance} required minLength={10} maxLength={2000}/></label>)}<label>Design summary<textarea name="design-summary" defaultValue={map.design?.summary} required minLength={10} maxLength={4000}/></label><label>Design decisions<textarea name="design-decisions" defaultValue={map.design?.decisions.join('\n')} required/></label><label>Risks and assumptions<textarea name="design-risks" defaultValue={map.design?.risks.join('\n')}/></label>{map.tasks.map(task => <label key={task.id}>{task.id}: Task<input name={task.id} defaultValue={task.title} required minLength={3} maxLength={200}/><textarea aria-label={task.id + ' details'} name={task.id + '-details'} defaultValue={task.details.join('\n')} required maxLength={15000}/></label>)}<div className="editor-actions"><button type="button" onClick={() => setEditing(false)}>Cancel</button><button className="primary" disabled={busy}>Save refined draft</button></div></form>}
      <section className="view" role="tabpanel">
      {tab === 'Requirements' && <RequirementsOutline map={map}/>}
      {tab === 'Design' && <ArchitectureDiagram key={`architecture:${map.id}`} map={map}/>}
      {tab === 'Design' && <SnapshotDetails snapshot={map.planningSnapshot}/>}
      {tab === 'Design' && map.design && <details className="design-copy"><summary>Proposed design notes</summary><p>{map.design.summary??'No proposed design accepted.'}</p><ul>{(map.design.decisions??[]).map((decision, i) => <li key={i}>{decision}</li>)}</ul>{(map.design.risks??[]).length > 0 && <details><summary>Risks and assumptions</summary><ul>{map.design.risks.map((risk, i) => <li key={i}>{risk}</li>)}</ul></details>}</details>}
      {tab === 'Design' && map.generation?.qualityAssessment && <details className="design-copy"><summary>Requirement coverage · model-reviewed</summary><p className="muted">{map.generation.qualityAssessment.scope}</p>{(map.generation.qualityAssessment.coverage??[]).map(row => <div className="file" key={row.requirement}><code>{row.requirement}</code><div><strong>{(row.tasks??[]).join(', ')}</strong><p>{map.generation.qualityAssessment.requirements?.find(item => item.id === row.requirement)?.reason}</p></div></div>)}</details>}
      {tab === 'Design' && map.graph.referenceEvidence?.length > 0 && <details className="design-copy"><summary>Existing data contracts ({map.graph.referenceEvidence.length})</summary>{map.graph.referenceEvidence.map(ref => <div className="file" key={ref.file}><FileCode2 size={17}/><div><code>{ref.projectName}/{ref.path}</code><small>{ref.symbols.map(symbol => `${symbol.name}:${symbol.line}`).join(' · ')}</small>{ref.facts.map(fact => <small key={`${fact.table}:${fact.operation}`}>{fact.table} · {fact.operation} · line {fact.line}{fact.columns.length ? ` · ${fact.columns.join(', ')}` : ''}</small>)}<small>{ref.evidence}</small></div><span className="badge">{ref.readOnly ? 'Reference only' : 'Selected project'}</span></div>)}</details>}
      {['Security', 'Code Review','Test Suite'].includes(tab) && <LockedSection key={`${map.id}:${tab}`} section={tab} project={project} submit={body=>api('premium/access-request',body)}/>}
      {tab === 'Design' && <details><summary>Files and dependency evidence</summary><div className="section-title">Grounded references <span>{map.graph.nodes.length}</span></div>{map.graph.nodes.map(node => <div className="file" key={node.file}><FileCode2 size={17}/><div><code>{node.path}</code><small>{node.symbols.map(symbol => `${symbol.name}:${symbol.line}`).join(' · ')}</small>{node.facts?.length > 0 && <small>{node.facts.filter(item => item.fact.startsWith('HTTP')).map(item => `${item.fact}:${item.line}`).join(' · ')}</small>}</div><span className="badge">{node.evidenceKind?.includes('integration-point') ? 'Integration point' : node.matched ? 'Matched' : 'Connected'}</span></div>)}<h2 className="subheading">Dependency impact</h2>{map.graph.edges.length ? map.graph.edges.map((edge, index) => <div className="edge" key={index}><code>{edge.from.slice(map.project.length + 1)}</code><ArrowRight size={14}/><code>{edge.to.slice(map.project.length + 1)}</code></div>) : <p className="muted">No connected import edges found.</p>}<details className="warnings"><summary>Evidence limitations ({map.graph.warnings.length})</summary>{map.graph.warnings.map(warning => <p key={warning}>{warning}</p>)}</details></details>}
      {tab === 'Tasks' && <><TasksOutline map={map}/><p className="notice">Handoff prepares instructions for your agent. It does not run code.</p></>}
      </section><div className="sync-note">Project context: {map.projectContext?.state ?? 'loading'} · Change plan stored separately · Live sync · Completion is agent-reported</div>{tab === 'Tasks' && map.tasks.filter(task => task.state === 'in-progress').map(task => <form className="editor" key={task.id} onSubmit={event => { event.preventDefault(); perform(async () => { await mutate('complete', task.id, { evidence }); setEvidence(''); }); }}><label>Outcome for {task.id}<textarea value={evidence} onChange={event => setEvidence(event.target.value)} required minLength={10} maxLength={8000} placeholder="Commands run, results, remaining risks…"/></label><button className="primary" disabled={busy}>Record reported completion</button></form>)}</>}
      {map?.memoryPublication&&<div className="memory-publication" role="status">{map.memoryPublication.stage==='draft-review-required'?'Memory draft':'Memory handoff'}: {map.memoryPublication.state}{map.memoryPublication.error&&<span> · {map.memoryPublication.error}</span>}{['pending','out-of-sync'].includes(map.memoryPublication.state)&&<button disabled={busy} onClick={()=>perform(async()=>{await projectApi('map',{action:'sync_memory',id:map.id});setMap(await projectApi('getmap',{id:map.id}));})}>Retry memory sync</button>}</div>}
      {handoff && <section className="handoff"><div className="section-title">Agent handoff<button aria-label="Copy handoff" title="Copy handoff" onClick={() => perform(async () => { await navigator.clipboard.writeText(JSON.stringify(handoff, null, 2)); setCopied(true); })}>{copied ? <Check size={16}/> : <Copy size={16}/>}</button></div><h2>{handoff.task.title}</h2><code>{handoff.project}</code></section>}
    </main></div></div>;
}
createRoot(document.getElementById('root')).render(<PremiumApp RoadmapApp={App}/>);
