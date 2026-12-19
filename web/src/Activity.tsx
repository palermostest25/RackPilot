import {emptyWake,jobResult,remainingDelay} from './routine'
import {useState} from 'react'
import {ArrowRight} from 'lucide-react'
import {api,notify,operator,type Props} from './shared'
import {Action,Badge,download,when} from './ui'

export function Plan({plan}:{plan:any}){
 return <div className="stack"><div className="between"><h3>Plan · {plan.kind}</h3><small>Estimated {Math.ceil(plan.estimated_sec/60)} min</small></div>
 {(plan.warnings||[]).map((w:string,i:number)=><div key={i} className="notice warn">{w}</div>)}
 <div>{plan.steps?.map((s:any)=><div className="item" key={s.idx}><div className="row"><span className="badge">Stage {s.stage}</span><strong>{s.name}</strong><ArrowRight size={14}/>{s.action}<small>{s.timeout_sec}s timeout</small></div>{s.blocked&&<div className="bad">{s.blocked}</div>}{s.note&&<small>{s.note}</small>}</div>)}
 {plan.excluded?.map((x:any)=><p key={x.system_id} className="muted">{x.name} excluded · {x.reason}</p>)}
 {!plan.steps?.length&&<p>No executable steps.</p>}</div></div>
}
export function Manual({data,refresh,systems}:Props&{systems:string[]}){
 const [plan,set]=useState<any>(),[action,choose]=useState('shutdown')
 const request={systems,action}
 const run=async(dry_run:boolean)=>{
 const confirm=action.toUpperCase()
 if(!dry_run&&prompt('Issue '+action+' commands now for the reviewed plan? This can interrupt services. Type '+confirm+' to proceed.')!==confirm)return
 const job=await api('execute',{...request,dry_run,confirm:dry_run?'':confirm});notify('Job '+job.state);refresh();location.hash='activity'
 }
 return <div className="card stack"><div className="between"><strong>{systems.length} selected</strong><div className="row"><select aria-label="Power action" value={action} onChange={e=>{set(null);choose(e.target.value)}}><option value="shutdown">Graceful shutdown</option><option value="startup">Startup</option></select>
 <Action className="primary" run={async()=>set(await api('plan',request))}>Preview plan</Action></div></div>
 {plan&&<><Plan plan={plan}/>{!!plan.steps?.length&&operator(data)&&<div className="row"><Action className="primary" run={()=>run(true)}>Run dry test</Action><Action className="danger" disabled={!data.settings["automation.armed"]} run={()=>run(false)}>{data.demo?'Simulate':'Execute'} {action} now</Action>{!data.settings["automation.armed"]&&<small>Live actions require the automation master switch in Settings.</small>}</div>}</>}
 </div>
}
export function Events({items}:{items:any[]}){return <div>{items.map((e:any)=><div className="item" key={e.seq}><div className="between"><div className="row"><Badge value={e.severity}/><strong>{e.category}</strong></div><small>{when(e.ts)}</small></div><div>{e.message}</div>{e.detail&&<details><summary><small>{[e.actor,e.target].filter(Boolean).join(' · ')||'Details'}</small></summary><pre>{JSON.stringify(e.detail,null,2)}</pre></details>}</div>)}{!items.length&&<small>No events to display.</small>}</div>}
function StepProgress({step:s,active,timezone}:{step:any,active:boolean,timezone:string}){
 const booting=active && s.action==='start' && s.state==='issued'
 if(booting)return <div className="stack">
   <div className="row"><Badge value="starting"/><strong>{s.name}</strong>{s.method?.replaceAll('_',' ')}</div>
   <span>Waiting for the host to come online. Checking until {when(s.deadline,timezone)}.</span>
   <details><summary>Connection details</summary><small>{s.op?.detail} {s.last_error||s.evidence?.detail}</small></details>
 </div>
 return <>
 <div className="row"><Badge value={s.state}/><strong>{s.name}</strong>{s.action}{s.method?' · '+s.method.replaceAll('_',' '):''}<small>{s.attempts>0 && 'Attempts '+s.attempts+'/'+s.max_attempts+' · '}{when(s.updated_at,timezone)}</small></div>
 {(s.last_error||s.blocked_by)&&<p className={s.state==='pending'?'muted':'bad'}>{s.last_error||s.blocked_by}</p>}
 {s.evidence?.source&&<details><summary>Evidence · {s.evidence.source} · {s.evidence.state}</summary><small>{s.evidence.detail}</small></details>}
 </>
}
function Job({data,refresh,j,simple}:Props&{j:any;simple?:boolean}){
 const maxDelay=remainingDelay(data,j)
 const [minutes,set]=useState(Math.min(30,maxDelay))
 const active=['pending','running','blocked'].includes(j.state),can=operator(data)&&j.priority<100&&active
 function command(action:string,label:string,idx?:number){return <Action className="small" disabled={action==='delay'&&!(Number.isInteger(minutes)&&minutes>0&&minutes<=maxDelay)} question={action==='recheck'?undefined:label+'? '+(action==='start_now'?'This starts it immediately, ignoring order and anything else still starting. A power-button relay is only pressed while the system is not answering.':action==='skip'?'This skips the shutdown and its paired startup.':action==='retry'?'This may issue another power command. Check actual state first.':'Already issued commands cannot be undone.')} run={async()=>{await api('job',{id:j.id,action,idx,minutes:action==='delay'?minutes:undefined});refresh();notify('Request accepted')}}>{label}</Action>}
 return <details className="card" open={active}><summary><span className="row"><Badge value={emptyWake(j)?"failed":j.state}/>{j.kind}{j.dry_run?' · dry run':''} <small>{when(j.created_at,data.settings['general.timezone'])} · {j.reason}</small></span>{simple && <small>{jobResult(j)}</small>}</summary>
 <div className="stack"><small>{j.id} · {j.requested_by} · policy {j.policy_version}</small>{j.summary}
 {j.state==='pending'&&<p>Scheduled for {when(j.not_before,data.settings["general.timezone"])} · {Math.max(0,Math.ceil((Date.parse(j.not_before)-Date.now())/60000))} min remaining</p>}
 {can&&<div className="row">{j.state==='pending'?command('cancel','Cancel pending job'):command('abort','Abort remaining steps')}
 {j.state==='pending'&&!j.meta?.test_run&&j.meta?.schedule_id&&j.kind==='shutdown'&&<>{command('skip','Skip tonight')}{maxDelay>0&&<><label>Delay (min)<input type="number" min="1" max={maxDelay} list="delays" value={minutes||''} onChange={e=>set(e.target.valueAsNumber)}/><datalist id="delays">{[15,30,60,120].map(n=><option key={n}>{n}</option>)}</datalist></label>{command('delay','Delay shutdown')}<small>Up to {maxDelay} min. The startup time stays the same.</small></>}</>}</div>}
 <div>{j.steps?.map((s:any)=><div key={s.idx} className="item"><StepProgress step={s} active={active} timezone={data.settings['general.timezone']}/>
 {can&&j.kind==='startup'&&j.state!=='pending'&&s.action==='start'&&!s.attempts&&['manual','blocked','failed'].includes(s.state)&&<div className="row">{command('start_now','Start now',s.idx)}</div>}
 {['manual','unknown','blocked','failed','done_unverified'].includes(s.state)&&<div className="row"><small>Check independent power evidence and resolve dependency failures. For guests, review <a href="#proxmox">Proxmox</a>.</small>{can&&<>{command('recheck','Recheck state',s.idx)}{command('retry','Retry step',s.idx)}</>}</div>}</div>)}</div>
 {j.plan&&<details><summary>Original plan</summary><Plan plan={j.plan}/></details>}</div></details>
}
export default function ActivityPage(p:Props & {simple?:boolean}){
 const [q,set]=useState(''),[tab,choose]=useState(p.simple?'Jobs':'All')
 const filter=(v:any)=>JSON.stringify(v).toLowerCase().includes(q.toLowerCase())
 const jobs=p.data.jobs.filter(filter),events=p.data.events.filter(filter)
 return <div className="stack"><div className="row"><input type="search" aria-label="Filter activity" placeholder="Filter by system, event, state or actor" value={q} onChange={e=>set(e.target.value)}/><select aria-label="Activity type" value={tab} onChange={e=>choose(e.target.value)}><option>All</option><option>Jobs</option><option>Events</option></select><button onClick={()=>download('activity.json',{jobs:tab==='Events'?[]:jobs,events:tab==='Jobs'?[]:events})}>Export visible</button></div>
 {tab!=='Events'&&(jobs.length?jobs.map((j:any)=><Job key={j.id} {...p} j={j}/>):<small>No matching jobs.</small>)}
 {tab!=='Jobs'&&<section className="card"><h2>Event log</h2><Events items={events}/></section>}</div>
}
