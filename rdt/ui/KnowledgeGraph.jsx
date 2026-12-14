import React, {useEffect,useMemo,useState} from 'react';
import dagre from '@dagrejs/dagre';
import {RefreshCw,Search,ZoomIn,ZoomOut,Maximize2} from 'lucide-react';

export default function KnowledgeGraph({project}){
  const [data,setData]=useState(null),[error,setError]=useState(''),[query,setQuery]=useState(''),[focus,setFocus]=useState(''),[zoom,setZoom]=useState(1),[revision,setRevision]=useState(0);
  useEffect(()=>{
    const controller=new AbortController();setData(null);setFocus('');setError('');
    fetch(`/api/observability/workspace?project=${encodeURIComponent(project)}`,{signal:controller.signal,headers:{Authorization:`Bearer ${sessionStorage.getItem('infimium-private-session')??''}`}})
      .then(async response=>{const body=await response.json();if(!response.ok)throw new Error(body.error??'Graph unavailable');return body;})
      .then(setData).catch(error=>{if(error.name!=='AbortError')setError(error.message);});
    return()=>controller.abort();
  },[project,revision]);
  const layout=useMemo(()=>{
    if(!data)return null;
    const neighborhood=new Set([focus]);
    if(focus)for(const edge of data.edges){if(edge.source===focus)neighborhood.add(edge.target);if(edge.target===focus)neighborhood.add(edge.source);}
    const matches=data.nodes.filter(node=>(!focus||neighborhood.has(node.id))&&(!query||node.label.toLowerCase().includes(query.toLowerCase())));
    const nodes=matches.slice(0,40),ids=new Set(nodes.map(node=>node.id));
    const edges=data.edges.filter(edge=>ids.has(edge.source)&&ids.has(edge.target)).slice(0,100);
    const graph=new dagre.graphlib.Graph().setGraph({rankdir:'LR',ranksep:70,nodesep:24,marginx:24,marginy:24}).setDefaultEdgeLabel(()=>({}));
    for(const node of nodes)graph.setNode(node.id,{width:220,height:60});
    for(const edge of edges)graph.setEdge(edge.source,edge.target);
    dagre.layout(graph);
    return {nodes:nodes.map(node=>({...node,...graph.node(node.id)})),edges:edges.map(edge=>({...edge,points:graph.edge(edge.source,edge.target).points})),width:graph.graph().width||600,height:graph.graph().height||200,total:matches.length};
  },[data,focus,query]);
  return <section className="knowledge-view" aria-label="Knowledge graph">
    <div className="section-toolbar"><label className="graph-search"><Search size={16}/><input aria-label="Search graph" placeholder="Search files or projects" value={query} onChange={event=>setQuery(event.target.value)}/></label><div className="toolbar-controls"><button className="icon-button" title="Refresh graph" aria-label="Refresh graph" onClick={()=>setRevision(n=>n+1)}><RefreshCw size={16}/></button><button className="icon-button" title="Zoom out" aria-label="Zoom out" onClick={()=>setZoom(n=>Math.max(.4,n-.2))}><ZoomOut size={16}/></button><button className="icon-button" title="Zoom in" aria-label="Zoom in" onClick={()=>setZoom(n=>Math.min(2,n+.2))}><ZoomIn size={16}/></button><button className="icon-button" title="Reset graph" aria-label="Reset graph" onClick={()=>{setFocus('');setQuery('');setZoom(1);}}><Maximize2 size={16}/></button></div></div>
    {error&&<p role="alert" className="error">{error}</p>}
    {!data&&!error&&<p className="empty-line">Loading indexed graph...</p>}
    {layout&&<><div className="graph-meta"><span>{layout.nodes.length} of {layout.total} matching nodes · {layout.edges.length} connections</span>{focus&&<button onClick={()=>setFocus('')}>Clear focus</button>}</div><div className="graph-viewport"><svg role="img" aria-label="Indexed dependencies" width={Math.max(600,layout.width)*zoom} height={Math.max(200,layout.height)*zoom} viewBox={`0 0 ${Math.max(600,layout.width)} ${Math.max(200,layout.height)}`}>
      <defs><marker id="premium-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="currentColor"/></marker></defs>
      {layout.edges.map((edge,i)=><polyline key={i} points={edge.points.map(p=>`${p.x},${p.y}`).join(' ')} fill="none" stroke="currentColor" opacity=".35" markerEnd="url(#premium-arrow)"><title>{edge.type}</title></polyline>)}
      {layout.nodes.map(node=><g key={node.id} role="button" tabIndex={0} aria-label={`Focus ${node.label}`} onClick={()=>setFocus(node.id)} onKeyDown={event=>{if(event.key==='Enter'||event.key===' '){event.preventDefault();setFocus(node.id);}}} transform={`translate(${node.x-110},${node.y-30})`}><rect width="220" height="60" rx="5" className={node.id===focus?'focused':''}/><text x="12" y="24">{node.label.length>28?`${node.label.slice(0,25)}...`:node.label}</text><text x="12" y="44" className="graph-node-type">{node.type}</text><title>{node.label}</title></g>)}
    </svg></div>{!layout.nodes.length&&<p className="empty-line">No matching indexed nodes.</p>}</>}
  </section>;
}
