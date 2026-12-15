import dagre from '@dagrejs/dagre';
import {createRouter} from './vendor/archify/renderers/architecture/routing.mjs';

export function architectureGraph(map, { detail = 'modules', proposed = false } = {}) {
  const architecture = map.analysis?.architecture_map ?? { existing: map.graph?.nodes ?? [], connections: map.graph?.edges ?? [] };
  const files = new Map(), groups = new Map(), relations = new Map();
  const relative = path => path.startsWith(map.project + '/') ? path.slice(map.project.length + 1) : path;
  for (const item of architecture?.existing ?? []) files.set(relative(item.path), { ...item, symbols:item.symbols??[],path: relative(item.path), indexed: true });
  for (const edge of architecture?.connections ?? []) for (const path of [edge.from, edge.to]) {
    const local = relative(path);
    if (!files.has(local)) files.set(local, { path: local, symbols: [], indexed: false });
  }
  const keyFor = path => {
    if (detail === 'files') return path;
    if (path.startsWith('/')) return path.slice(0, path.lastIndexOf('/'));
    const parts = path.split('/');
    if (parts.length === 1 || parts.length === 2 && /^(main|index|app|server)\./.test(parts[1])) return path;
    return parts.slice(0, parts[0] === 'supabase' && parts[1] === 'functions' ? 3 : Math.min(2, parts.length - 1)).join('/');
  };
  for (const file of files.values()) {
    const id = keyFor(file.path);
    if (!groups.has(id)) groups.set(id, { id, label: id.startsWith('/') ? id.split('/').slice(-3).join('/') : id, kind: file.path.startsWith('/') ? 'Workspace dependency' : detail === 'files' || id === file.path ? 'File' : 'Module', files: [], proposed: false });
    groups.get(id).files.push(file);
  }
  const all = [...groups.values()];
  const nodes = all.slice(0, 24), visible = new Set(nodes.map(n => n.id));
  let internal = 0, omittedEdges = 0;
  function connect(from, to, kind, evidence) {
    if (!visible.has(from) || !visible.has(to)) { omittedEdges++; return; }
    if (from === to) { internal++; return; }
    const key = JSON.stringify([from, to, kind]);
    if (!relations.has(key)) relations.set(key, { id: key, from, to, kind, evidence: [] });
    relations.get(key).evidence.push(evidence);
  }
  for (const edge of architecture?.connections ?? []) connect(keyFor(relative(edge.from)), keyFor(relative(edge.to)), 'indexed-import', { from: relative(edge.from), to: relative(edge.to) });
  let omittedTasks = 0;
  if (proposed) {
    const tasks = map.tasks ?? [];
    omittedTasks = Math.max(0, tasks.length - 8);
    for (const task of tasks.slice(0, 8)) {
      const id = 'task:' + task.id;
      nodes.push({ id, label: task.title, kind: task.id + ' · Proposed task', files: [], proposed: true, task });
      visible.add(id);
      const text = [task.title, ...(task.details ?? [])].join('\n');
      for (const file of files.values()) {
        // Match a complete literal path, not a keyword similarity or invented runtime relation.
        const escaped = file.path.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
        if (new RegExp('(?<![\\w./-])' + escaped + '(?![\\w./-])').test(text)) connect(id, keyFor(file.path), 'proposed-target', { task: task.id, path: file.path });
      }
    }
  }
  const edges = [...relations.values()];
  const graph = new dagre.graphlib.Graph({ multigraph: true });
  graph.setGraph({ rankdir: 'LR', ranksep: 85, nodesep: 30, marginx: 28, marginy: 28 });
  graph.setDefaultEdgeLabel(() => ({}));
  nodes.forEach(node => graph.setNode(node.id, { width: 230, height: 100 }));
  edges.forEach(edge => graph.setEdge(edge.from, edge.to, {}, edge.id));
  dagre.layout(graph);
  const placed=nodes.map(n=>({...n,...graph.node(n.id)}));
  const boxes=new Map(placed.map(node=>[node.id,{x:node.x-node.width/2,y:node.y-node.height/2,width:node.width,height:node.height,cx:node.x,cy:node.y}]));
  const router=createRouter(boxes,edges,{distinctAutomaticPorts:true,preferReadableRoutes:true});
  const routed=edges.map(edge=>{const route=router.pathFor(edge);return {...edge,path:route.d,points:route.points.map(([x,y])=>({x,y}))};});
  const extent=routed.flatMap(edge=>edge.points);
  return { nodes:placed, edges:routed, width:Math.max(graph.graph().width||500,...extent.map(point=>point.x+28)), height:Math.max(graph.graph().height||200,...extent.map(point=>point.y+28)), router:'Archify',internal, omittedNodes: all.length - Math.min(24, all.length), omittedEdges, omittedTasks };
}

export function wrapLabel(text, limit = 27) {
  const parts = [];
  let rest = text;
  while (rest.length && parts.length < 2) {
    if (rest.length <= limit) { parts.push(rest); rest = ''; break; }
    let end = Math.max(rest.lastIndexOf('/', limit), rest.lastIndexOf(' ', limit));
    if (end < limit / 2) end = limit; else end++;
    parts.push(rest.slice(0, end).trim()); rest = rest.slice(end).trim();
  }
  if (rest) parts[parts.length - 1] = parts[parts.length - 1].slice(0, limit - 3) + '...';
  return parts;
}
