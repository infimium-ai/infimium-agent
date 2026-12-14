import React, { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { Activity, Archive, ArrowLeft, Brain, CalendarDays, ChevronLeft, ChevronRight, LayoutDashboard, ListTodo, LockKeyhole, Moon, Network, Plus, RefreshCw, Sun, TerminalSquare, Trash2, Wallet, X,Search,PanelLeftClose,PanelLeftOpen } from 'lucide-react';
import logo from './assets/infimium-logo.png';
import './dashboard.css';
import {PromptPreview} from './PromptPreview.jsx';
import { ViewBoundary } from './ViewBoundary.jsx';
import {EngineeringInsights,RecentChanges,RepositoryCards} from './RuntimeViews.jsx';
import {ProjectContext} from './ProjectContext.jsx';

const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
const today = () => new Intl.DateTimeFormat('en-CA', { timeZone: zone, year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date());
const navigation = [ ['dashboard', 'Dashboard', LayoutDashboard], ['calendar', 'Intent Queue', CalendarDays], ['roadmaps', 'Change Plans', ListTodo], ['pulse', 'Engineering Insights', Activity], ['memory', 'Project memory', Brain], ['graph', 'Knowledge graph', Network], ['index', 'Index & logs', TerminalSquare], ['economics', 'Token economics', Wallet] ];
const token = () => sessionStorage.getItem('infimium-private-session') ?? '';
const Observability = lazy(() => import('./Observability.jsx'));
const Calendar = lazy(() => import('./Calendar.jsx'));
const KnowledgeGraph = lazy(() => import('./KnowledgeGraph.jsx'));
async function api(route, body, signal) {
  const response = await fetch(`/api/${route}`, { method: body ? 'POST' : 'GET', headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${token()}` }, body: body ? JSON.stringify(body) : undefined, signal });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error ?? 'Request failed.');
  return result;
}
function readRoute() {
  const q = new URLSearchParams(location.search);
  return { project: q.get('project') ?? '', view: [...navigation.map(n => n[0]), 'map'].includes(q.get('view')) ? q.get('view') : 'dashboard', id: q.get('map') ?? '' };
}

function Heatmap({ data, year, onYear, selected, onSelect }) {
  const [mode, setMode] = useState('scheduled');
  const counts = new Map((mode === 'scheduled' ? data?.days : data?.activity)?.map(item => [item.date, item.count]) ?? []);
  const start = new Date(`${year}-01-01T12:00:00Z`), end = new Date(`${year + 1}-01-01T12:00:00Z`), cells = [];
  for (let time = start.getTime(); time < end.getTime(); time += 86400000) cells.push(new Date(time).toISOString().slice(0, 10));
  const count = [...counts.values()].reduce((sum, n) => sum + n, 0);
  return <section className="activity-band" aria-label="Project contribution calendar">
    <div className="section-toolbar"><h2>Project activity <span>{count} {mode === 'scheduled' ? 'scheduled prompts' : 'roadmap-days with activity'}</span></h2><div className="toolbar-controls"><div className="segmented" aria-label="Activity metric"><button aria-pressed={mode === 'scheduled'} onClick={() => setMode('scheduled')}>Scheduled</button><button aria-pressed={mode === 'activity'} onClick={() => setMode('activity')}>Activity</button></div><button className="icon-button" title="Previous year" aria-label="Previous year" onClick={() => onYear(year - 1)}><ChevronLeft size={15}/></button><span className="year">{year}</span><button className="icon-button" title="Next year" aria-label="Next year" onClick={() => onYear(year + 1)}><ChevronRight size={15}/></button></div></div>
    <div className="heatmap-scroll"><div className="heatmap-months" style={{gridTemplateColumns:`repeat(${Math.ceil((cells.length+start.getUTCDay())/7)},14px)`}}>{Array.from({length:12},(_,month)=>{const offset=Math.round((Date.UTC(year,month,1,12)-start.getTime())/86400000);return <span key={month} style={{gridColumn:Math.floor((offset+start.getUTCDay())/7)+1}}>{new Intl.DateTimeFormat('en',{month:'short',timeZone:'UTC'}).format(new Date(Date.UTC(year,month,1)))}</span>;})}</div><div className="heatmap"><div className="weekday-labels">{['Sun','Mon','Tue','Wed','Thu','Fri','Sat'].map(day=><span key={day}>{day}</span>)}</div><div className="heatmap-grid">{Array.from({ length: start.getUTCDay() }, (_, i) => <span key={`pad-${i}`}/>)}{cells.map(date => { const n = counts.get(date) ?? 0; return <button key={date} className={`heat-cell level-${Math.min(n, 4)} ${selected === date ? 'chosen' : ''}`} title={`${date}: ${n} ${mode === 'scheduled' ? 'scheduled prompts' : 'roadmaps with activity'}`} aria-label={`${date}: ${n} ${mode}`} aria-pressed={selected === date} onClick={() => onSelect(date)}/>; })}</div></div></div>
    <div className="heatmap-caption"><span>{mode === 'scheduled' ? 'Planned dates, not completed work' : 'Distinct roadmaps edited per day, not completion counts'}{data?.activityLimited && ' · Event limit reached'}</span><span className="heatmap-legend">Less {[0, 1, 2, 3, 4].map(n => <i key={n} className={`heat-cell level-${n}`}/>)} More</span></div>
  </section>;
}

function ScheduleEditor({ project, item, date, onClose, onSaved, model }) {
  const [task, setTask] = useState(''), [day, setDay] = useState(item?.date ?? date), [saving, setSaving] = useState(false), [error, setError] = useState('');
  const key = useRef(crypto.randomUUID()), dialog = useRef(null);
  useEffect(() => { dialog.current.showModal(); }, []);
  async function save(generate) {
    setSaving(true); setError('');
    try {
      const result = await api('premium/schedule', { project_path: project, ...(item ? { action: 'reschedule', id: item.id, revision: item.revision } : { action: 'create', task, requestKey: key.current }), date: day || null, timezone: zone });
      if (generate) {
        try { await api('premium/schedule', { project_path: project, action: 'generate', id: result.id, revision: result.mapRevision }); }
        catch (error) { onSaved(result, `Prompt saved. Generation could not start: ${error.message}`); return; }
      }
      onSaved(result);
    } catch (error) { setError(error.message); } finally { setSaving(false); }
  }
  return <dialog className="schedule-dialog" ref={dialog} onCancel={event => { event.preventDefault(); if (!saving) onClose(); }}>
    <div className="section-toolbar"><h2>{item ? 'Reschedule prompt' : 'Schedule a prompt'}</h2><button className="icon-button" title="Close" aria-label="Close" disabled={saving} onClick={onClose}><X size={18}/></button></div>
    <form onSubmit={event => { event.preventDefault(); save(false); }}>
      {item ? <p className="scheduled-title">{item.title}</p> : <label>What needs to change?<textarea autoFocus value={task} onChange={event => { setTask(event.target.value); key.current = crypto.randomUUID(); }} required minLength={3} maxLength={8000} placeholder="Describe the feature or fix..."/></label>}
      {!item&&<PromptPreview request={task} project={project} disabled={saving} onRefined={value=>{setTask(value);key.current=crypto.randomUUID();}}/>}
      <label>Planned date<input type="date" value={day ?? ''} onChange={event => { setDay(event.target.value); key.current = crypto.randomUUID(); }}/></label><p className="field-note">{zone} · {day ? 'Draft generates when due while Premium is running' : 'Backlog · generate manually'}</p>
      {error && <p role="alert" className="error">{error}</p>}
      <div className="dialog-actions"><button type="button" onClick={onClose} disabled={saving}>Cancel</button><button className="primary" disabled={saving || (!item && task.trim().length < 3)}>{saving ? 'Saving...' : item ? 'Save date' : 'Save prompt'}</button>{!item && model && <button type="button" className="secondary" disabled={saving || task.trim().length < 3} onClick={() => save(true)}>Save & generate</button>}</div>
    </form>
  </dialog>;
}

function TaskList({ data, busy, onOpen, onEdit, onArchive, onGenerate, onDelete, model, archived }) {
  if (!data) return <p className="empty-line">Loading scheduled prompts...</p>;
  if (!data.items.length) return <p className="empty-line">{archived ? 'No archived prompts.' : 'No prompts scheduled. Your next idea starts here.'}</p>;
  return <div className="schedule-list">{data.items.map(item => <article key={item.id} className="schedule-row">
    <button className="schedule-open" onClick={() => onOpen(item.id)}><span className={`state-dot ${item.job?.state === 'running' ? 'running' : item.state}`}/><span><strong>{item.title}</strong><small>{item.date ?? 'Backlog'} · {item.job?.state === 'running' ? 'Generating' : item.job?.state === 'failed' || item.job?.state === 'interrupted' ? 'Generation needs attention' : item.state.replaceAll('-', ' ')} · {item.completed}/{item.total} reported complete</small></span></button>
    <div className="schedule-actions">{!archived && model && !item.approved && !item.completed && item.job?.state !== 'running' && <button disabled={busy} onClick={() => onGenerate(item)}>{item.job?.state === 'failed' || item.job?.state === 'interrupted' ? 'Retry generation' : 'Generate'}</button>}<button className="icon-button" title={`Reschedule ${item.title}`} aria-label={`Reschedule ${item.title}`} disabled={busy} onClick={() => onEdit(item)}><CalendarDays size={16}/></button><button className="icon-button" title={archived ? 'Restore prompt' : 'Archive prompt'} aria-label={archived ? `Restore ${item.title}` : `Archive ${item.title}`} disabled={busy || item.job?.state === 'running'} onClick={() => onArchive(item)}>{archived ? <RefreshCw size={16}/> : <Archive size={16}/>}</button><button className="icon-button" title={`Delete ${item.title}`} aria-label={`Delete ${item.title}`} disabled={busy || item.job?.state === 'running'} onClick={() => onDelete(item)}><Trash2 size={16}/></button></div>
    {item.job?.error && <p className="job-error" role="status">{item.job.error}</p>}
  </article>)}</div>;
}

function ProjectPage({ project, view, RoadmapApp, roadmapId, onOpen, onBack, onProject,theme, model }) {
  const [day, setDay] = useState(today()), [year, setYear] = useState(Number(today().slice(0, 4))), [data, setData] = useState(null), [summary, setSummary] = useState(null);
  const [error, setError] = useState(''), [busy, setBusy] = useState(false), [editor, setEditor] = useState(null), [archived, setArchived] = useState(false), [offset, setOffset] = useState(0), [tick, setTick] = useState(0);
  const [syncState,setSyncState]=useState('Connecting'),[syncError,setSyncError]=useState('');
  const [calendarRange,setCalendarRange]=useState(null);
  const changeRange=useCallback(range=>setCalendarRange(previous=>previous?.from===range.from&&previous?.to===range.to?previous:range),[]);
  const refresh = () => setTick(value => value + 1);
  const isSchedule = ['dashboard', 'calendar', 'roadmaps'].includes(view);
  useEffect(() => { setOffset(0); setData(null); }, [day, view, archived]);
  useEffect(() => {
    if (!isSchedule) return;
    let stopped = false, timer, controller, retry = 2000;
    async function load() {
      if (document.hidden) { setSyncState('Paused'); timer = setTimeout(load, 2000); return; }
      controller = new AbortController();
      try {
        const result = await api('premium/schedule', { action: 'list', project_path: project, from: day, to: day, timezone: zone, all: view === 'roadmaps', includeBacklog:view==='roadmaps', archived, offset, limit: 30 }, controller.signal);
        const totals = await api('premium/schedule', { action: 'list', project_path: project, ...(view==='calendar'&&calendarRange?calendarRange:{from: `${year}-01-01`, to: `${year}-12-31`}), timezone: zone, limit: 1 }, controller.signal);
        if (!stopped) { setData(result); setSummary(totals); setSyncState('Live'); setSyncError(''); retry = 2000; }
      } catch (error) { if (!stopped && error.name !== 'AbortError') { setSyncState('Offline'); setSyncError(error.message); retry = Math.min(retry * 2, 15000); } }
      if (!stopped) timer = setTimeout(load, retry);
    }
    load();
    return () => { stopped = true; clearTimeout(timer); controller?.abort(); };
  }, [project, day, year, view, isSchedule, archived, offset, tick,calendarRange]);
  async function act(fn) { setBusy(true); setError(''); try { await fn(); refresh(); } catch (error) { setError(error.message); } finally { setBusy(false); } }
  const selectedDay = date => { setDay(date); setYear(Number(date.slice(0, 4))); };
  const name = navigation.find(n => n[0] === view)?.[1] ?? 'Change plan';
  const todayItems=(data?.items??[]).filter(item=>item.date===summary?.today);
  return <>
    <div className="page-heading"><div>{view === 'map' ? <button className="back-link" onClick={onBack}><ArrowLeft size={15}/> Change Plans</button> : <h1>{name}</h1>}</div><div className="toolbar-controls">{isSchedule && <><span className="live-label" data-state={syncState}>{syncState}<i/></span><button className="icon-button" title="Refresh" aria-label="Refresh" onClick={refresh}><RefreshCw size={16}/></button><button className="primary" onClick={() => setEditor({})}><Plus size={16}/> New intent</button></>}</div></div>
    {isSchedule&&syncError&&<p role="alert" className="error">Live sync unavailable: {syncError}</p>}
    {view==='dashboard'&&day===summary?.today&&todayItems.length>0&&<section className="due-reminder" aria-label="Today's scheduled roadmaps"><div className="section-toolbar"><div><span className="eyebrow">TODAY · {day}</span><h2>{todayItems.length} scheduled {todayItems.length===1?'intent':'intents'}</h2></div><span>{todayItems.filter(item=>item.state==='review-required').length} ready for review · {todayItems.filter(item=>['running','queued'].includes(item.job?.state)).length} generating · {todayItems.filter(item=>item.state==='needs-attention'||['failed','interrupted'].includes(item.job?.state)).length} need attention</span></div></section>}
    {error && <div role="alert" className="error">{error}<button className="icon-button" title="Dismiss error" aria-label="Dismiss error" onClick={() => setError('')}><X size={14}/></button></div>}
    {view === 'map' ? <div className="map-embedded"><ViewBoundary key={`${project}:${roadmapId}`}><RoadmapApp projectPath={project} roadmapId={roadmapId} onDeleted={onBack}/></ViewBoundary></div> : !isSchedule ? <ViewBoundary key={`${project}:${view}`}><Suspense fallback={<p className="empty-line">Loading project view...</p>}>{view==='graph'?<KnowledgeGraph project={project}/>:view==='pulse'?<EngineeringInsights project={project}/>:<>{['memory','index'].includes(view)&&<RecentChanges project={project}/>}{view==='memory'?<ProjectContext project={project}/>:<Observability view={view} project={project} theme={theme}/>}</>}</Suspense></ViewBoundary> : <>
      {view==='dashboard'&&<RepositoryCards selected={project} onSelect={onProject}/>}
      {view === 'dashboard' && <><div className="dashboard-metrics"><div><span>Due intents</span><strong>{summary?.dashboard?.dueIntents??0}</strong></div><div><span>Plans to review</span><strong>{summary?.dashboard?.plansToReview??0}</strong></div><div><span>In progress</span><strong>{summary?.dashboard?.inProgress??0}</strong></div><div><span>Need attention</span><strong className={summary?.dashboard?.needsAttention?'warning-value':''}>{summary?.dashboard?.needsAttention??0}</strong></div></div><Heatmap data={summary} year={year} onYear={setYear} selected={day} onSelect={selectedDay}/></>}
      {view === 'calendar' && <Suspense fallback={<p className="empty-line">Loading calendar...</p>}><Calendar day={day} days={summary?.days ?? []} onSelect={selectedDay} onRange={changeRange}/></Suspense>}
      
      <section className="agenda"><div className="section-toolbar"><h2>{view === 'roadmaps' ? 'All change plans' : 'Scheduled intents'}</h2><div className="toolbar-controls">{view !== 'roadmaps' && <input type="date" aria-label="Agenda date" value={day} onChange={event => event.target.value && selectedDay(event.target.value)}/>}<label className="archive-filter"><input type="checkbox" checked={archived} onChange={event => setArchived(event.target.checked)}/> Archived</label></div></div>
        <TaskList data={data} busy={busy} archived={archived} model={model} onOpen={onOpen} onEdit={item => setEditor({ item })} onArchive={item => act(() => api('premium/schedule', { project_path: project, action: 'archive', id: item.id, revision: item.revision, archived: !item.archived }))} onGenerate={item => act(async () => { if (item.generation?.mode === 'local-model' && !window.confirm('Replace this unapproved draft with a new generated plan?')) return; await api('premium/schedule', { project_path: project, action: 'generate', id: item.id, revision: item.mapRevision }); })} onDelete={item => act(async () => { if (!window.confirm(`Delete "${item.title}" and its roadmap? This cannot be undone.`)) return; await api('map', { project_path: project, action: 'delete', id: item.id, revision: item.mapRevision, confirmDelete: true }); })}/>
        {data && data.total > 30 && <div className="pagination"><span>{offset + 1}-{Math.min(offset + data.items.length, data.total)} of {data.total}</span><button className="icon-button" title="Previous page" aria-label="Previous page" disabled={!offset} onClick={() => setOffset(Math.max(0, offset - 30))}><ChevronLeft size={16}/></button><button className="icon-button" title="Next page" aria-label="Next page" disabled={data.nextOffset === null} onClick={() => setOffset(data.nextOffset)}><ChevronRight size={16}/></button></div>}
      </section>
    </>}
    {editor && <ScheduleEditor key={project} project={project} item={editor.item} date={day} model={model} onClose={() => setEditor(null)} onSaved={(item, warning) => { setEditor(null); if (warning) setError(warning); if (item.date) selectedDay(item.date); refresh(); }}/ >}
  </>;
}

export function PremiumApp({ RoadmapApp }) {
  const [route, setRoute] = useState(readRoute), [projects, setProjects] = useState([]), [status, setStatus] = useState(null), [error, setError] = useState(''), [workspacePath, setWorkspacePath] = useState('');
  const [theme, setTheme] = useState(() => localStorage.getItem('infimium-premium-theme') === 'light' ? 'light' : 'dark');
  const [collapsed,setCollapsed]=useState(()=>localStorage.getItem('infimium-sidebar-collapsed')==='true'),[search,setSearch]=useState('');
  useEffect(()=>localStorage.setItem('infimium-sidebar-collapsed',String(collapsed)),[collapsed]);
  const selections = useRef({});
  const navigate = useCallback(next => { setRoute(current => { const result = { ...current, ...next }; const q = new URLSearchParams({ project: result.project, view: result.view }); if (result.id && result.view === 'map') q.set('map', result.id); history.pushState(null, '', `${location.pathname}?${q}`); return result; }); }, []);
  useEffect(() => { const listener = () => setRoute(readRoute()); window.addEventListener('popstate', listener); return () => window.removeEventListener('popstate', listener); }, []);
  useEffect(() => { document.documentElement.dataset.theme = theme; localStorage.setItem('infimium-premium-theme', theme); }, [theme]);
  useEffect(() => {
    const controller = new AbortController();
    (async () => { const state = await api('status', undefined, controller.signal), list = await api('workspace', undefined, controller.signal); setStatus(state); setProjects(list); setRoute(current => ({ ...current, project: current.project || state.project })); })().catch(error => { if (error.name !== 'AbortError') setError(error.message); });
    return () => controller.abort();
  }, []);
  function switchProject(project) { selections.current[route.project] = { view: route.view, id: route.id }; navigate({ project, ...(selections.current[project] ?? { view: 'dashboard', id: '' }) }); }
  const registered = projects.some(p => p.project === route.project);
  return <div className="premium-shell"><header className="premium-header"><a className="brand" href="/" onClick={event => { event.preventDefault(); navigate({ view: 'dashboard', id: '' }); }}><img src={logo} alt="Infimium"/><span>Infimium <strong>Premium</strong></span></a><div className="toolbar-controls"><span className="private"><LockKeyhole size={13}/> Private preview</span><button className="icon-button" title={theme === 'dark' ? 'Light mode' : 'Dark mode'} aria-label={theme === 'dark' ? 'Light mode' : 'Dark mode'} onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}>{theme === 'dark' ? <Sun size={17}/> : <Moon size={17}/>}</button></div></header>
    <div className={`premium-layout ${collapsed?'sidebar-collapsed':''}`}><aside className="premium-sidebar"><div className="sidebar-title"><label htmlFor="premium-project">WORKSPACE / PROJECT</label><button className="icon-button" title={collapsed?'Expand navigation':'Collapse navigation'} aria-label={collapsed?'Expand navigation':'Collapse navigation'} onClick={()=>setCollapsed(!collapsed)}>{collapsed?<PanelLeftOpen size={16}/>:<PanelLeftClose size={16}/>}</button></div><select id="premium-project" title="Selected project" value={registered ? route.project : ''} onChange={event => switchProject(event.target.value)}><option value="" disabled>Select project</option>{[...new Set(projects.map(p => p.workspace))].map(workspace => <optgroup key={workspace} label={workspace.split('/').pop()}>{projects.filter(p => p.workspace === workspace).map(p => <option key={p.project} value={p.project}>{p.name}</option>)}</optgroup>)}</select>
      <details className="workspace-register"><summary>Add workspace</summary><form onSubmit={async event => { event.preventDefault(); try { setProjects(await api('workspace', { path: workspacePath })); setWorkspacePath(''); setError(''); } catch (error) { setError(error.message); } }}><label>Local path<input required value={workspacePath} onChange={event => setWorkspacePath(event.target.value)}/></label><button className="secondary">Add workspace</button></form></details>
      <label className="sidebar-search"><Search size={14}/><input aria-label="Search navigation" placeholder="Search views" value={search} onChange={event=>setSearch(event.target.value)}/></label>
      <nav aria-label="Premium navigation">{[['BUILD',navigation.slice(0,3)],['OBSERVE',navigation.slice(3)]].map(([group,items])=><div className="sidebar-group" key={group}><span>{group}</span>{items.filter(([,label])=>label.toLowerCase().includes(search.toLowerCase())).map(([id, label, Icon]) => <button key={id} title={label} className={route.view === id || (route.view === 'map' && id === 'roadmaps') ? 'selected' : ''} onClick={() => navigate({ view: id, id: '' })}><Icon size={17}/><span>{label}</span></button>)}</div>)}</nav><footer><LockKeyhole size={13}/><span>Local SQLite · Private preview</span></footer></aside>
      <main className="premium-main">{error && <p role="alert" className="error">{error}</p>}{registered ? <ProjectPage key={route.project} project={route.project} view={route.view} roadmapId={route.id} RoadmapApp={RoadmapApp} theme={theme} model={status?.model} onProject={switchProject} onOpen={id => navigate({ view: 'map', id })} onBack={() => navigate({ view: 'roadmaps', id: '' })}/> : <p className="empty-line">{projects.length ? 'Select a registered project to continue.' : 'Loading local workspace...'}</p>}</main>
    </div>
  </div>;
}
