import React, { useEffect, useRef, useState } from 'react';
import FullCalendar from '@fullcalendar/react';
import dayGridPlugin from '@fullcalendar/daygrid';
import interactionPlugin from '@fullcalendar/interaction';
import { ChevronLeft, ChevronRight } from 'lucide-react';

const dateString=date=>`${date.getFullYear()}-${String(date.getMonth()+1).padStart(2,'0')}-${String(date.getDate()).padStart(2,'0')}`;
export default function Calendar({day,days,onSelect,onRange}) {
  const calendar=useRef(null),[title,setTitle]=useState('');
  useEffect(()=>{calendar.current?.getApi().gotoDate(day);},[day]);
  return <div className="premium-calendar"><div className="section-toolbar"><h2>{title}</h2><div className="toolbar-controls"><button className="icon-button" title="Previous month" aria-label="Previous month" onClick={()=>calendar.current.getApi().prev()}><ChevronLeft size={17}/></button><button className="secondary" onClick={()=>{calendar.current.getApi().today();onSelect(dateString(new Date()));}}>Today</button><button className="icon-button" title="Next month" aria-label="Next month" onClick={()=>calendar.current.getApi().next()}><ChevronRight size={17}/></button></div></div>
    <FullCalendar ref={calendar} plugins={[dayGridPlugin,interactionPlugin]} initialView="dayGridMonth" height="auto" fixedWeekCount={false} initialDate={day} headerToolbar={false} dateClick={info=>onSelect(info.dateStr)} datesSet={info=>{setTitle(info.view.title);const last=new Date(info.end);last.setDate(last.getDate()-1);onRange({from:dateString(info.start),to:dateString(last)});}} events={days.map(d=>({id:d.date,title:`${d.count} prompt${d.count===1?'':'s'}`,start:d.date,allDay:true}))} eventClick={info=>onSelect(info.event.startStr)} dayCellClassNames={info=>dateString(info.date)===day?['selected-day']:[]}/>
  </div>;
}
