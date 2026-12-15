import React, {useState} from 'react';
import { Save, Sparkles, X } from 'lucide-react';
import {PromptPreview} from './PromptPreview.jsx';

export function RequestEditor({ map, busy, canGenerate, cancel, save }) {
  const [request,setRequest]=useState(map.title),[clarification,setClarification]=useState(map.clarification??'');
  return <form className="editor request-editor" onSubmit={event => {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    save(String(data.get('request')), String(data.get('clarification')), event.nativeEvent.submitter?.value === 'generate');
  }}>
    <div className="request-editor-heading"><h2>Edit request</h2><button type="button" disabled={busy} onClick={cancel} aria-label="Close request editor" title="Close request editor"><X size={18}/></button></div>
    <label htmlFor="map-request">What do you want to build?</label><textarea id="map-request" name="request" value={request} onChange={event=>setRequest(event.target.value)} autoFocus required minLength={3} maxLength={8000}/>
    <label htmlFor="map-clarification">Clarification</label><textarea id="map-clarification" name="clarification" value={clarification} onChange={event=>setClarification(event.target.value)} maxLength={4000} placeholder="For example: Protect both notification edge functions. Keep order delivery working. Propose a sensible limit for me to review."/>
    <PromptPreview request={request} project={map.project} disabled={busy} onRefined={setRequest}/>
    <div className="editor-actions"><button type="button" disabled={busy} onClick={cancel}>Cancel</button><button type="submit" value="save" disabled={busy}><Save size={15}/>Save request</button>{canGenerate && <button className="primary" type="submit" value="generate" disabled={busy}><Sparkles size={15}/>{busy ? 'Generating...' : 'Save and generate'}</button>}</div>
  </form>;
}
