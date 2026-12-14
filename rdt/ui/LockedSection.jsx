import React,{useEffect,useRef,useState} from 'react';
import {LockKeyhole,X,Send} from 'lucide-react';
import './locked-section.css';

export const accessMessage='Contact team@infimium.com for the full software change layer orchestrator.';
export function LockedSection({section,project,submit}){
  const [open,setOpen]=useState(false);
  return <section className="locked-section"><LockKeyhole size={24}/><h2>{section}</h2><p>Not available in this edition.</p><button className="secondary" title={accessMessage} onClick={()=>setOpen(true)}>Request access</button><a href="mailto:team@infimium.com">team@infimium.com</a>{open&&<AccessForm project={project} submit={submit} onClose={()=>setOpen(false)}/>}</section>;
}
function AccessForm({project,submit,onClose}){
  const ref=useRef(null),requestKey=useRef(crypto.randomUUID()),[busy,setBusy]=useState(false),[result,setResult]=useState(null),[error,setError]=useState('');
  useEffect(()=>ref.current.showModal(),[]);
  return <dialog className="access-dialog" ref={ref} onCancel={event=>{event.preventDefault();if(!busy)onClose();}}><div className="section-toolbar"><h2>Software change layer access</h2><button className="icon-button" title="Close" aria-label="Close" disabled={busy} onClick={onClose}><X size={18}/></button></div><p>{accessMessage}</p>{result?<div role="status"><p>{result.message}</p><button onClick={onClose}>Close</button></div>:<form onSubmit={async event=>{event.preventDefault();const fields=new FormData(event.currentTarget);setBusy(true);setError('');try{setResult(await submit({project_path:project,requestKey:requestKey.current,name:String(fields.get('name')),email:String(fields.get('email')),company:String(fields.get('company')),useCase:String(fields.get('useCase')),consent:fields.get('consent')==='on'}));}catch(error){setError(error.message);}finally{setBusy(false);}}}><label>Name<input name="name" required minLength={2} maxLength={100} autoComplete="name"/></label><label>Work email<input name="email" type="email" required maxLength={254} autoComplete="email"/></label><label>Company<input name="company" maxLength={150} autoComplete="organization"/></label><label>What would you like to automate?<textarea name="useCase" required minLength={10} maxLength={3000}/></label><label className="consent"><input type="checkbox" name="consent" required/>Send these contact details to Infimium. No project source or memory will be included.</label>{error&&<p role="alert" className="error">{error}</p>}<button className="primary" disabled={busy}><Send size={15}/>{busy?'Submitting...':'Send request'}</button></form>}</dialog>;
}
