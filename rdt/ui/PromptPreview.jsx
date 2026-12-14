import React,{useEffect,useRef,useState} from 'react';
import {WandSparkles,Undo2,LoaderCircle} from 'lucide-react';
import './prompt-preview.css';

export function PromptPreview({request,project,onRefined,disabled=false}) {
  const current=useRef({request,project}),[busy,setBusy]=useState(false),[error,setError]=useState(''),[original,setOriginal]=useState(null),controller=useRef(null);
  current.current={request,project};
  useEffect(()=>()=>controller.current?.abort(),[]);
  useEffect(()=>{setError('');setOriginal(null);controller.current?.abort();setBusy(false);},[project]);
  async function refine(){
    const captured={request,project};controller.current?.abort();const operation=new AbortController();controller.current=operation;setBusy(true);setError('');
    try{
      const response=await fetch('/api/map',{method:'POST',headers:{'Content-Type':'application/json',Authorization:`Bearer ${sessionStorage.getItem('infimium-private-session')??''}`},body:JSON.stringify({action:'refine_prompt',task:request,modelRefine:true,...(project?{project_path:project}:{})}),signal:operation.signal});
      const data=await response.json();if(!response.ok)throw new Error(data.error??'Refinement failed.');
      if(current.current.project!==captured.project||current.current.request!==captured.request)return;
      if(data.refined===captured.request){setError('The engine suggested no wording changes.');return;}
      setOriginal(captured.request);onRefined?.(data.refined);
    }catch(error){if(error.name!=='AbortError'&&controller.current===operation)setError(error.message);}finally{if(controller.current===operation)setBusy(false);}
  }
  return <div className="prompt-refine"><button type="button" className="icon-button" title="Refine" aria-label="Refine wording" disabled={disabled||busy||request.trim().length<3||!onRefined} onClick={refine}>{busy?<LoaderCircle size={17} className="refine-spinner"/>:<WandSparkles size={17}/>}</button>{busy&&<span role="status">Refining...</span>}{original&&!busy&&<button type="button" className="icon-button" title="Undo refinement" aria-label="Undo refinement" disabled={disabled} onClick={()=>{onRefined(original);setOriginal(null);}}><Undo2 size={15}/></button>}{error&&<span role="alert">{error}</span>}</div>;
}
