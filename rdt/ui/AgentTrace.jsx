import React,{useEffect,useMemo,useRef,useState} from 'react';
import {Bot,Cpu,Wrench,FileText,Pause,Play,RotateCcw,ChevronDown,ChevronRight,AlertCircle} from 'lucide-react';
import {traceRows,traceResult,traceTokens} from './engine-trace-data.mjs';
import './engine-trace.css';

const icons={agent:Bot,model:Cpu,tool:Wrench,io:FileText};
const seconds=ms=>ms<1000?`${Math.round(ms)}ms`:`${(ms/1000).toFixed(1)}s`;

export function AgentTrace({runs=[]}) {
  const [selected,setSelected]=useState(''),[position,setPosition]=useState(null),[playing,setPlaying]=useState(false),[expanded,setExpanded]=useState(false),[detail,setDetail]=useState(null),[now,setNow]=useState(Date.now());
  const last=useRef(null);
  const run=runs.find(item=>item.id===selected)??runs[0];
  const live=run?.state==='running';
  const duration=Math.max(1,(run?.finished_at??now)-(run?.started_at??now));
  const rows=useMemo(()=>traceRows(run,now),[run,now]);
  const head=live?duration:Math.min(position??duration,duration);
  const tokens=traceTokens(run);
  useEffect(()=>{setPosition(null);setPlaying(false);setDetail(null);},[run?.id]);
  useEffect(()=>{
    if(!live)return;
    const timer=setInterval(()=>setNow(Date.now()),1000);
    return()=>clearInterval(timer);
  },[live]);
  useEffect(()=>{
    if(!playing||live)return;
    if(window.matchMedia('(prefers-reduced-motion: reduce)').matches){setPlaying(false);setPosition(duration);return;}
    let frame;
    last.current=null;
    const tick=time=>{
      if(document.hidden){last.current=time;frame=requestAnimationFrame(tick);return;}
      const delta=last.current===null?0:time-last.current;
      last.current=time;
      setPosition(value=>{const next=Math.min(duration,(value??0)+delta);if(next>=duration)setPlaying(false);return next;});
      frame=requestAnimationFrame(tick);
    };
    frame=requestAnimationFrame(tick);
    return()=>cancelAnimationFrame(frame);
  },[playing,live,duration]);
  if(!run)return <section className="engine-trace empty-trace"><h2>Engine execution</h2><p>No recorded generation yet.</p></section>;
  const visible=expanded?rows:rows.slice(0,8);
  return <section className="engine-trace" aria-label="Engine execution trace">
    <div className="trace-header"><div><h2>Engine execution</h2><span>{run.model??'No model'} · {rows.length} recorded spans</span></div><span className={`trace-state ${run.state}`}>{live?'Live':run.state}</span></div>
    <div className="trace-run-picker"><label htmlFor="trace-run">Run</label><select id="trace-run" value={run.id} onChange={event=>setSelected(event.target.value)}>{runs.map(item=><option key={item.id} value={item.id}>{new Date(item.started_at).toLocaleString()} · {item.state} · {item.id.slice(0,8)}</option>)}</select></div>
    <div className="trace-scroll"><div className="trace-table">
      <div className="trace-ruler"><span>Stage</span><div>{[0,1,2,3,4].map(i=><span key={i} style={{left:`${i*25}%`}}>{seconds(duration*i/4)}</span>)}</div><span>Result / duration</span></div>
      {visible.map(span=>{
        const Icon=icons[span.kind]??Wrench,finished=span.finished_at!==null&&head>=span.end,waiting=head<span.start;
        const width=Math.max(.35,100*(Math.min(head,span.end)-span.start)/duration);
        return <button className={`trace-row ${waiting?'waiting':''} ${span.state}`} key={span.id} aria-label={`${span.label}: ${traceResult(span)}`} onClick={()=>setDetail(detail?.id===span.id?null:span)}>
          <span className="trace-label" style={{paddingLeft:12+span.depth*12}}><Icon size={15}/><code>{span.label}</code>{span.metrics?.attempt>1&&<small>×{span.metrics.attempt}</small>}</span>
          <span className="trace-lane"><span className="trace-playhead" style={{left:`${100*head/duration}%`}}/>{!waiting&&<span className={`trace-span ${span.kind}`} style={{left:`${100*span.start/duration}%`,width:`${width}%`}}/>}</span>
          <span className="trace-result">{finished?traceResult(span):waiting?'Queued':live&&span.state==='running'?'Running':'Replaying'}<small>{seconds(Math.max(0,Math.min(head,span.end)-span.start))}</small></span>
        </button>;
      })}
    </div></div>
    {rows.length>8&&<button className="trace-expand" onClick={()=>setExpanded(!expanded)}>{expanded?<ChevronDown size={14}/>:<ChevronRight size={14}/>} {expanded?'Collapse stages':`Show all ${rows.length} stages`}</button>}
    {detail&&<div className="trace-detail"><strong>{detail.label}</strong>{detail.metrics?.error&&<p><AlertCircle size={14}/>{detail.metrics.error}</p>}<dl>{Object.entries(detail.metrics??{}).filter(([key])=>key!=='error').map(([key,value])=><React.Fragment key={key}><dt>{key}</dt><dd>{value===null?'Not reported':String(value)}</dd></React.Fragment>)}</dl></div>}
    <div className="trace-transport"><button disabled={live} title={playing?'Pause replay':'Play recorded run'} aria-label={playing?'Pause replay':'Play recorded run'} onClick={()=>{if(head>=duration)setPosition(0);setPlaying(!playing);}}>{playing?<Pause size={16}/>:<Play size={16}/>}</button><button disabled={live} aria-label="Reset replay" title="Reset replay" onClick={()=>{setPosition(0);setPlaying(false);}}><RotateCcw size={15}/></button><input type="range" aria-label="Replay position" min="0" max={duration} value={head} disabled={live} onChange={event=>{setPlaying(false);setPosition(Number(event.target.value));}}/><code>{seconds(head)} / {seconds(duration)}</code></div>
    <div className="trace-footnote">{tokens.known?`${tokens.input.toLocaleString('en-US')} input / ${tokens.output.toLocaleString('en-US')} output tokens reported by runtime`:'Token counts not reported for this run'} · {live?'Recording actual engine events':'Recorded execution'} · {run.state==='completed'?'Planning finished; user approval still required':'No successful plan implied'}</div>
  </section>;
}
