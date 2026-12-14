import React,{useEffect,useState} from 'react';
import {RefreshCw,Search,Copy,Check} from 'lucide-react';
import './project-context.css';

export function ProjectContext({project}){
  const [context,setContext]=useState(null),[error,setError]=useState(''),[query,setQuery]=useState(''),[tick,setTick]=useState(0),[copied,setCopied]=useState(false);
  useEffect(()=>{setQuery('');setCopied(false);setError('');},[project]);
  useEffect(()=>{let stopped=false,timer,controller;const read=async()=>{controller=new AbortController();try{const response=await fetch('/api/premium/context',{method:'POST',headers:{'Content-Type':'application/json',Authorization:`Bearer ${sessionStorage.getItem('infimium-private-session')??''}`},body:JSON.stringify({project_path:project}),signal:controller.signal});const data=await response.json();if(!response.ok)throw new Error(data.error??'Context unavailable.');if(!stopped){setContext(data);setError('');}}catch(error){if(!stopped&&error.name!=='AbortError')setError(error.message);}if(!stopped)timer=setTimeout(read,5000);};setContext(null);read();return()=>{stopped=true;clearTimeout(timer);controller?.abort();};},[project,tick]);
  const notes=(context?.ledger??[]).filter(item=>`${item.key} ${item.category} ${item.value}`.toLowerCase().includes(query.toLowerCase()));
  const overview=context?.overview;
  const structure=context?.indexedStructure;
  const summary=overview?.summary??(context?.ledger??[]).find(item=>/overview|codebase.*context/i.test(item.key)&&item.value.length>80)?.value;
  const copy=async()=>{try{await navigator.clipboard.writeText([summary,structure&&`Observed index: ${structure.files} files, ${structure.symbols} declarations. Folders: ${structure.folders.map(folder=>folder.path).join(', ')}. Entry candidates: ${structure.entryCandidates.join(', ')}. ${structure.policy}`,...notes.map(note=>`${note.category}: ${note.value}`)].filter(Boolean).join('\n\n'));setCopied(true);}catch(error){setError(error.message);}};
  return <section className="project-context">
    <div className="section-toolbar"><h2>Repository context</h2><div className="toolbar-controls">
      <button className="icon-button" title="Copy project context" aria-label="Copy project context" disabled={!context} onClick={copy}>{copied?<Check size={16}/>:<Copy size={16}/>}</button>
      <button className="icon-button" title="Refresh context" aria-label="Refresh context" onClick={()=>{setTick(value=>value+1);setCopied(false);}}><RefreshCw size={16}/></button>
    </div></div>
    {error&&<p role="alert" className="error">{error}</p>}
    {!context?<p className="empty-line">Loading saved repository context...</p>:<>
      <p className="context-summary">{summary??'No repository overview has been saved in Infimium memory yet.'}</p>
      {context.state==='unavailable'&&<p role="status">Project memory is unavailable. No context has been inferred.</p>}
      {structure&&<div className="indexed-context">
        <div className="section-toolbar"><h3>Indexed repository structure</h3><span>{structure.files} files · {structure.symbols} declarations</span></div>
        <div className="indexed-context-columns"><div><h4>Source folders</h4><ul>{structure.folders.map(folder=><li key={folder.path}><code>{folder.path}</code><span>{folder.files}</span></li>)}</ul></div>
          <div><h4>Source formats</h4><ul>{structure.extensions.map(item=><li key={item.extension}><code>{item.extension}</code><span>{item.files}</span></li>)}</ul></div>
          <div><h4>Entry candidates</h4>{structure.entryCandidates.map(path=><p key={path}><code>{path}</code></p>)}{!structure.entryCandidates.length&&<p>No conventional entry filename captured.</p>}</div>
        </div>
      </div>}
      {overview&&<div className="context-facts">{['frameworks','languages','entryPoints','modules','commands'].map(key=>overview[key]&&<details key={key}><summary>{key.replace(/([A-Z])/g,' $1')}</summary><pre>{typeof overview[key]==='string'?overview[key]:JSON.stringify(overview[key],null,2)}</pre></details>)}</div>}
      <div className="context-search"><Search size={15}/><input aria-label="Filter repository context" value={query} onChange={event=>setQuery(event.target.value)} placeholder="Find decisions, conventions or context..."/></div>
      <div className="context-notes">{notes.map((note,i)=><article key={`${note.key}:${i}`}><div><span>{note.category}</span><h3>{note.key.replaceAll('_',' ')}</h3></div><p>{note.value}</p></article>)}{!notes.length&&<p className="empty-line">No matching saved context.</p>}</div>
      <p className="runtime-status">Saved project memory · Read-only background, not the current task · Confirm remembered facts against the current index.</p>
    </>}
  </section>;
}
