import React, { useEffect, useId, useMemo, useRef, useState } from 'react';
import { ZoomIn, ZoomOut, Maximize, X, Boxes, FileCode2 } from 'lucide-react';
import { architectureGraph, wrapLabel } from './architecture-graph.mjs';
import './architecture.css';

export function ArchitectureDiagram({ map }) {
  const [detail, setDetail] = useState('modules'), [proposed, setProposed] = useState(false);
  const [selected, setSelected] = useState(null), [zoom, setZoom] = useState(1);
  const viewport = useRef(null), drag = useRef(null), arrow = useId().replaceAll(':', '');
  const graph = useMemo(() => architectureGraph(map, { detail, proposed }), [map, detail, proposed]);
  useEffect(() => {
    const element = viewport.current;
    if (!element) return;
    const fit = () => setZoom(Math.max(.7,Math.min(1,(element.clientWidth-16)/graph.width)));
    const observer = new ResizeObserver(fit); observer.observe(element); fit();
    return () => observer.disconnect();
  }, [graph.width, graph.height, detail, proposed]);
  const current = graph.nodes.find(n => n.id === selected);
  const links = graph.edges.filter(e => e.from === selected || e.to === selected);
  const neighbors = new Set([selected, ...links.flatMap(e => [e.from, e.to])]);
  const select = id => setSelected(value => value === id ? null : id);
  const reset = () => { setZoom(1); if (viewport.current) viewport.current.scrollTo(0, 0); };
  return <div className="architecture-diagram"><h2>Architecture map</h2>
    <div className="architecture-toolbar">
      <div className="diagram-modes" role="group" aria-label="Architecture state">{['Existing', 'Proposed'].map((name, index) => <button key={name} aria-pressed={proposed === Boolean(index)} onClick={() => { setProposed(Boolean(index)); setSelected(null); reset(); }}>{name}</button>)}</div>
      <label className="diagram-detail"><Boxes size={15}/><select aria-label="Architecture detail" value={detail} onChange={e => { setDetail(e.target.value); setSelected(null); reset(); }}><option value="modules">Modules</option><option value="files">Files</option></select></label>
      <div className="diagram-zoom"><button title="Zoom out" aria-label="Zoom out" disabled={zoom <= .35} onClick={() => setZoom(z => Math.max(.35, z - .2))}><ZoomOut size={16}/></button><output>{Math.round(zoom * 100)}%</output><button title="Zoom in" aria-label="Zoom in" disabled={zoom >= 2} onClick={() => setZoom(z => Math.min(2, z + .2))}><ZoomIn size={16}/></button><button title="Fit diagram" aria-label="Fit diagram" onClick={() => { setZoom(Math.max(.7,Math.min(1,(viewport.current.clientWidth-16)/graph.width))); viewport.current.scrollTo(0, 0); }}><Maximize size={16}/></button></div>
    </div>
    <div className="diagram-legend"><span><i className="indexed-line"/>Indexed import</span>{proposed && <span><i className="proposed-line"/>Proposed task target</span>}<span>{graph.nodes.length} components · {graph.edges.length} connections</span></div>
    {!graph.nodes.length ? <p className="notice">No indexed architecture evidence available.</p> : <div className="diagram-viewport" ref={viewport} style={{height:Math.min(440,Math.max(180,graph.height*zoom+24))}} tabIndex={0} aria-label="Architecture canvas" onPointerDown={e => { if (e.target.closest('[role="button"]')) return; drag.current = { x: e.clientX, y: e.clientY, left: e.currentTarget.scrollLeft, top: e.currentTarget.scrollTop }; e.currentTarget.setPointerCapture(e.pointerId); }} onPointerMove={e => { if (drag.current) { e.currentTarget.scrollLeft = drag.current.left + drag.current.x - e.clientX; e.currentTarget.scrollTop = drag.current.top + drag.current.y - e.clientY; } }} onPointerUp={() => { drag.current = null; }} onPointerCancel={() => { drag.current = null; }}>
      <svg className="architecture-svg" width={graph.width * zoom} height={graph.height * zoom} viewBox={`0 0 ${graph.width} ${graph.height}`} aria-label="Indexed architecture diagram">
        <defs><marker id={arrow} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#60A5FA"/></marker><marker id={arrow + 'p'} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#AAA3FF"/></marker></defs>
        {graph.edges.map(edge => <path key={edge.id} className={`architecture-edge ${edge.kind === 'proposed-target' ? 'proposed' : ''}`} opacity={selected && !links.includes(edge) ? .12 : 1} d={edge.path} markerEnd={`url(#${arrow}${edge.kind === 'proposed-target' ? 'p' : ''})`}><title>{edge.kind === 'indexed-import' ? 'Imports' : 'Proposed target'}: {edge.from} → {edge.to}</title></path>)}
        {graph.nodes.map(node => <g key={node.id} role="button" tabIndex={0} aria-label={`Inspect ${node.label}`} aria-pressed={selected === node.id} className={`architecture-node ${node.proposed ? 'proposed' : ''} ${selected === node.id ? 'selected' : ''}`} transform={`translate(${node.x - node.width / 2},${node.y - node.height / 2})`} opacity={selected && !neighbors.has(node.id) ? .3 : 1} onClick={() => select(node.id)} onKeyDown={e => { if (['Enter', ' '].includes(e.key)) { e.preventDefault(); select(node.id); } }}>
          <title>{node.label}</title><rect width={node.width} height={node.height} rx="6"/><text className="node-kind" x="16" y="22">{node.kind}</text>{wrapLabel(node.label).map((line, index) => <text className="node-name" key={index} x="16" y={44 + index * 17}>{line}</text>)}<text className="node-count" x="16" y="85">{node.proposed ? 'Not implemented' : `${node.files.length} file${node.files.length === 1 ? '' : 's'} · ${node.files.reduce((count, f) => count + f.symbols.length, 0)} indexed symbols`}</text>
        </g>)}
      </svg>
    </div>}
    <div className="diagram-footnote">{graph.internal > 0 && <span>{graph.internal} imports within modules</span>}<span>Archify routing · Indexed imports, not runtime data flow</span>{proposed && <span>Dashed links require a literal task/file reference</span>}{Boolean(graph.omittedNodes || graph.omittedEdges || graph.omittedTasks) && <span>{graph.omittedNodes} components, {graph.omittedEdges} links and {graph.omittedTasks} tasks outside view limits</span>}</div>
    {current && <section className="architecture-evidence" aria-label="Component evidence"><div className="architecture-evidence-title"><FileCode2 size={16}/><h3>{current.label}</h3><button title="Close component evidence" aria-label="Close component evidence" onClick={() => setSelected(null)}><X size={16}/></button></div>{current.proposed && <><p>{current.task.state} · Requirements: {current.task.requirements.join(', ')}</p><ul>{current.task.details.map((text, i) => <li key={i}>{text}</li>)}</ul></>}{current.files.map(file => <div key={file.path} className="architecture-file"><code>{file.path}</code><small>{file.indexed ? 'Indexed symbols' : 'Import endpoint; symbols not loaded'}</small>{file.symbols.length > 0 && <p>{file.symbols.map(symbol => `${symbol.name}${symbol.line ? ':' + symbol.line : ''}`).join(' · ')}</p>}</div>)}<h3>Connection evidence</h3>{links.length ? links.map(edge => <div key={edge.id} className="architecture-file"><small>{edge.kind === 'indexed-import' ? 'Indexed import' : 'Proposed task target'}</small>{edge.evidence.map((e, i) => <p key={i}><code>{e.from ?? e.task}</code> → <code>{e.to ?? e.path}</code></p>)}</div>) : <p>No indexed connections in this view.</p>}</section>}
    {proposed && <details><summary>Proposed design notes</summary><p>{map.design?.summary ?? 'No proposed design.'}</p><ul>{(map.design?.decisions??[]).map((text, i) => <li key={i}>{text}</li>)}</ul></details>}
  </div>;
}
