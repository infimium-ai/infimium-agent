import React from 'react';
import {CheckCircle2,Circle,CircleDotDashed,Clock3,ChevronRight,ClipboardCheck} from 'lucide-react';
import './rdt-outline.css';

export function taskPresentation(task,tasks){
  if(task.state==='reported-complete')return {label:'Reported complete',tone:'complete',Icon:CheckCircle2};
  if(task.state==='in-progress')return {label:'In progress',tone:'active',Icon:CircleDotDashed};
  if((task.dependsOn??[]).some(id=>tasks.find(row=>row.id===id)?.state!=='reported-complete'))return {label:'Waiting',tone:'waiting',Icon:Clock3};
  return {label:'Pending',tone:'pending',Icon:Circle};
}
function OutlineRow({id,title,Icon=Circle,label,tone='pending',children,defaultOpen=false}){
  return <details className={`rdt-row ${tone}`} id={`rdt-${id}`} open={defaultOpen||undefined}><summary><ChevronRight className="rdt-chevron" size={15}/><Icon className="rdt-state-icon" size={18}/><code className="rdt-id">{id}</code><strong>{title}</strong><span className="rdt-state">{label}</span></summary><div className="rdt-children">{children}</div></details>;
}
function jumpTo(id){const row=document.getElementById(`rdt-${id}`);if(row){row.open=true;row.scrollIntoView({block:'center',behavior:matchMedia('(prefers-reduced-motion: reduce)').matches?'auto':'smooth'});row.querySelector('summary')?.focus({preventScroll:true});}}
export function RequirementsOutline({map}){
  return <div className="rdt-outline"><div className="section-title">Requirements <span>{map.requirements.length}</span></div>{map.requirements.map((req,index)=><OutlineRow key={`${map.id}:${req.id}`} id={req.id} title={req.text} label={map.approved?'Approved scope':'Draft scope'} Icon={ClipboardCheck} defaultOpen={index===0}><div className="rdt-step"><span>Acceptance</span><p>{req.acceptance}</p></div><div className="rdt-links">{map.tasks.filter(task=>task.requirements.includes(req.id)).length} linked tasks</div></OutlineRow>)}</div>;
}
export function TasksOutline({map}){
  return <div className="rdt-outline"><div className="section-title">Implementation tasks <span>{map.tasks.length}</span></div>{!map.tasks.length&&<p className="notice">No accepted implementation tasks yet.</p>}{map.tasks.map((task,index)=><OutlineRow key={`${map.id}:${task.id}`} id={task.id} title={task.title} {...taskPresentation(task,map.tasks)} defaultOpen={index===0}><div className="rdt-links">{task.dependsOn.length>0&&<><span>After</span>{task.dependsOn.map(id=><button key={id} className="rdt-link" title={`Open prerequisite ${id}`} onClick={()=>jumpTo(id)}>{id}</button>)}</>}<span>Requirements</span>{task.requirements.map(id=><code key={id}>{id}</code>)}</div>{task.details.map((detail,i)=><div className="rdt-step" key={i}><span>{index+1}.{i+1}</span><p>{detail}</p></div>)}{task.evidence&&<div className="rdt-step rdt-evidence"><span>Reported evidence</span><p>{task.evidence}</p></div>}</OutlineRow>)}</div>;
}
