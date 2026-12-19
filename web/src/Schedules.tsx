import {useState} from 'react'
import {Plus,Clock3} from 'lucide-react'
import {admin,type Props} from './shared'
import {fields,Choices,Form,Remove,save,when} from './ui'

const days=['Sun','Mon','Tue','Wed','Thu','Fri','Sat']
function minutes(v:string){if(!v)return 0;const [a,b]=v.split(':').map(Number);return a*60+b}
function hhmm(m:number){return [Math.floor(m/60),m%60].map(n=>String(n).padStart(2,'0')).join(':')}
function targets(d:any,s:any){const t=s.targets;return d.systems.filter((x:any)=>t.systems?.includes(x.id)||t.sites?.includes(x.site_id)||t.domains?.includes(x.domain_id)||x.group_ids?.some((id:string)=>t.groups?.includes(id)))}
export function Timeline({s}:{s:any}){
 const a=minutes(s.shutdown_at),b=s.start_enabled?minutes(s.start_at):1440
 const segment=(start:number,end:number)=><div style={{left:start/14.4+'%',width:(end-start)/14.4+'%'}}/>
 return <div><div className="between"><strong><Clock3 size={16}/> {s.shutdown_at} → {s.start_enabled?s.start_at+(a>b?' next day':''):'manual start'}</strong><small>{s.start_enabled?((1440+b-a)%1440/60).toLocaleString(undefined,{maximumFractionDigits:2})+' h off':'Shutdown only'}</small></div>
 <div className="timeline" aria-hidden>{a>b?<>{segment(a,1440)}{segment(0,b)}</>:segment(a,b)}</div><div className="between muted">{['00','06','12','18','24'].map(x=><small key={x}>{x}</small>)}</div></div>
}
function Editor({data,schedule,done}:{data:any,schedule:any,done:()=>void}){
 const [s,set]=useState(schedule),[date,select]=useState('')
 const f=fields(s,set),selected=targets(data,s)
 const a=minutes(s.shutdown_at),b=minutes(s.start_at)
 const kwh=selected.filter((x:any)=>!x.always_on&&!x.schedule_excluded&&!x.control_plane&&!x.maintenance).reduce((sum:number,x:any)=>sum+Math.max(0,x.watts_on-x.watts_standby),0)*((1440+b-a)%1440)/60000
 return <Form className="card stack" submit={async()=>{await save('schedule',s);done()}}>
 <div className="between"><h2>{s.id?'Edit schedule':'New schedule'}</h2><button type="button" onClick={done}>Cancel</button></div>
 <div className="fields">{f('name','Schedule name','text',{required:true})}</div>
 <Timeline s={s}/>
 <div className="grid">{['shutdown_at','start_at'].map((k,i)=><div key={k}>{f(k,i?'Startup time':'Shutdown time','time',{required:true,disabled:i===1&&!s.start_enabled})}<input aria-label={i?'Startup slider':'Shutdown slider'} type="range" min="0" max="1439" step="1" disabled={i===1&&!s.start_enabled} value={minutes(s[k])} aria-valuetext={s[k]} onChange={e=>set({...s,[k]:hhmm(e.target.valueAsNumber)})}/></div>)}</div>
 {f('start_enabled','Schedule paired startup','check')}
 <Choices label="Shutdown days" items={days} values={days.filter((_,i)=>s.days[i])} onChange={v=>set({...s,days:days.map(day=>v.includes(day))})}/>
 <Choices label="Systems" items={data.systems} values={s.targets.systems} onChange={v=>set({...s,targets:{...s.targets,systems:v}})}/>
 <div className="notice">{selected.length} direct targets · {selected.map((x:any)=>x.name).join(', ')}{s.start_enabled&&<div>Estimated {kwh.toFixed(2)} kWh saved per run from entered watts, before dependencies and exceptions.</div>}</div>
 {f('enabled','Enable schedule','check')}
 {f('armed','Arm live actions when master switch is enabled','check')}
 {(s.armed||s.outlet_cut)&&<div className="notice warn">Confirm successful dry runs, independent shutdown evidence, tested recovery and protected always-on loads before arming.</div>}
 <details className="advanced"><summary>Advanced</summary><div className="stack">
 <div className="fields">{f('timezone','Timezone override','text',{placeholder:data.settings['general.timezone']})}{f('warning_min','Advance warning (0–240 min)','number',{min:0,max:240,required:true})}{f('catch_up_min','Catch-up (min, 0 uses default)','number',{min:0,max:240,required:true})}{f('pause_until','Pause until (browser time)','datetime-local')}</div>
 <div className="row"><label>Skip shutdown date<input type="date" value={date} onChange={e=>select(e.target.value)}/></label><button type="button" disabled={!date||s.exceptions?.includes(date)} onClick={()=>{set({...s,exceptions:[...s.exceptions||[],date]});select('')}}>Add exception</button>{s.exceptions?.map((d:string)=><button key={d} type="button" aria-label={'Remove '+d} onClick={()=>set({...s,exceptions:s.exceptions.filter((v:string)=>v!==d)})}>{d} ×</button>)}</div>
 <div className="grid">{['groups','domains','sites'].map(k=><Choices key={k} label={k[0].toUpperCase()+k.slice(1)} items={data[k]} values={s.targets[k]} onChange={v=>set({...s,targets:{...s.targets,[k]:v}})}/>)}</div>
 {f('block_if_warning_undelivered','Block shutdown if warning delivery fails','check')}
 {f('outlet_cut','Request commissioned outlet cutoff after verified shutdown','check')}
 </div></details>
 <div className="between"><button className="primary">Save schedule</button><Remove kind="schedule" value={s} done={done}/></div></Form>
}
export default function Schedules({data,refresh}:Props){
 const [editing,edit]=useState<any>()
 const config=data.settings
 if(editing)return <Editor schedule={editing} data={data} done={()=>{edit(null);refresh()}}/>
 return <div className="stack"><div className="between"><span className="muted">Next 7 days · {config['general.timezone']}</span>{admin(data)&&<button className="primary" onClick={()=>edit({name:'',start_enabled:true,shutdown_at:'23:00',start_at:'07:00',warning_min:config['scheduler.warning_min']??30,catch_up_min:0,days:days.map(()=>true),enabled:true,targets:{},exceptions:[]})}><Plus/>New schedule</button>}</div>
 {!data.schedules.length&&<p className="notice">No schedules yet. Start in monitor mode and check the dry run in Activity.</p>}
 {data.schedules.map((s:any)=><section className="card stack" key={s.id}><div className="between"><div className="row"><h2>{s.name}</h2><span className={'badge '+(s.armed?'warn':'good')}>{!s.enabled?'Disabled':s.armed?(config['automation.armed']?'Live':'Armed · master off'):'Dry run'}</span></div>{admin(data)&&<button onClick={()=>edit(s)}>Edit schedule</button>}</div>
 <Timeline s={s}/><div className="between"><div>{days.filter((_,i)=>s.days[i]).join(' · ')} · {s.timezone||config['general.timezone']}</div><small>{s.warning_min} min notice</small></div>
 <div className="row">{targets(data,s).map((x:any)=><span className="badge" key={x.id}>{x.name}</span>)}</div>
 {s.pause_until&&<div>Paused until {when(s.pause_until)}</div>}{!!s.exceptions?.length&&<div>Exceptions · {s.exceptions.join(', ')}</div>}
 {data.upcoming.filter((x:any)=>x.schedule_id===s.id).slice(0,4).map((x:any)=><div className="between" key={x.key}><span>{when(x.at,config['general.timezone'])}</span>{x.kind}{x.skipped&&<span className="warn">{x.skipped}</span>}</div>)}
 </section>)}<a href="#activity">Review pending jobs, skip or delay →</a></div>
}
