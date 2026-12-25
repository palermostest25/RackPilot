import {useEffect,useState} from 'react'
import {Fan,ArrowUpRight} from 'lucide-react'
import {api,notify} from './shared'
import {currentState} from './routine'
import {Badge,Form,fields,when} from './ui'

// Display only. RackPilot never acts on a temperature, a fan, or Fan Control being away.
let shared:any,listeners=new Set<(v:any)=>void>(),timer:number|undefined
async function load(){try{shared=await api('thermal/state')}catch{if(shared)shared={...shared,stale:true}}listeners.forEach(f=>f(shared))}
function useThermal(){
 const [v,set]=useState<any>(shared)
 useEffect(()=>{listeners.add(set);if(listeners.size===1){load();timer=window.setInterval(()=>{if(!document.hidden)load()},20000)}else set(shared)
 return ()=>{listeners.delete(set);if(!listeners.size)clearInterval(timer)}},[])
 return v
}
const deg=(v:any)=>v==null?'—':Math.round(v)+' °C'
const pct=(v:any)=>v==null?'—':Math.round(v)+' %'
function view(t:any,data:any,system:any){
 const s=t.servers.find((x:any)=>x.id===t.hosts[system.id])
 const off=currentState(data,system.id)==='off'
 const old=!s||t.stale||s.health==='stale'
 // A host that is off on purpose has no readings; that is not a fault.
 const badge=off?'off':!s?'unknown':old?'stale':s.health==='ok'?'success':s.health
 const label=off?'host is off':!s?'not reported':old?'stale':s.health==='ok'?'normal':s.health
 return {s,off,old,badge,label}
}
function fans(s:any){
 const d=s.fans.map((f:any)=>f.duty_percent).filter((x:any)=>x!=null),bad=s.fans.filter((f:any)=>!f.healthy)
 return (d.length?(Math.min(...d)===Math.max(...d)?pct(d[0]):Math.round(Math.min(...d))+'–'+pct(Math.max(...d))):'—')+(bad.length?' · '+bad.map((f:any)=>f.name+' failed').join(', '):s.fans.length?` · ${s.fans.length} healthy`:'')
}
export function ThermalPanel({data,system}:{data:any,system:any}){
 const t=useThermal()
 if(!t?.url||!t.hosts[system.id])return null
 const {s,off,old,badge,label}=view(t,data,system)
 return <section className="stack" aria-label="Thermal status"><div className="between"><strong className="row"><Fan size={16}/>Thermal</strong><span className={'badge '+(badge==='success'?'good':badge==='critical'?'bad':badge==='off'?'':'warn')}>{label}</span></div>
 {s?<><div className="row"><span>CPU <strong>{deg(s.hottest_cpu_celsius)}</strong></span><span>Inlet <strong>{deg(s.inlet_celsius)}</strong></span>{s.hottest_drive_celsius!=null&&<span>Drives <strong>{deg(s.hottest_drive_celsius)}</strong></span>}<span>Fans <strong>{fans(s)}</strong></span>{s.profile?.name&&<span>Profile <strong>{s.profile.name}</strong></span>}</div>
 <small>{s.state} · {s.state_detail}{s.confirmed_minimum_percent!=null&&` · at least ${pct(s.confirmed_minimum_percent)}`}</small>
 {!off&&s.faults?.map((f:string)=><div className="notice bad" key={f}>{f}</div>)}
 {!off&&s.events?.slice(0,2).map((e:any,i:number)=><small key={i}>{when(e.at)} · {e.message}</small>)}</>:<small>Fan Control does not report this system.</small>}
 <small>{off?'The host is off. ':old&&t.error?t.error+' ':''}Last sample {when(s?.last_sample_at||'')} · <a href={t.url+(s?.path||'/')} target="_blank" rel="noreferrer">Open Fan Control <ArrowUpRight size={13}/></a></small></section>
}
export function ThermalCard({data}:{data:any}){
 const t=useThermal()
 const rows=t?.url?data.systems.filter((x:any)=>t.hosts[x.id]):[]
 if(!rows.length)return null
 return <section className="card"><div className="between"><h2><Fan size={18}/> Thermal</h2><a href={t.url} target="_blank" rel="noreferrer">Fan Control <ArrowUpRight size={15}/></a></div>
 {rows.map((x:any)=>{const {s,badge,label}=view(t,data,x);return <div className="between item" key={x.id}><div><strong>{x.name}</strong><br/><small>{s?`CPU ${deg(s.hottest_cpu_celsius)} · inlet ${deg(s.inlet_celsius)} · fans ${fans(s)}`:'Not reported'}</small></div><span className={'badge '+(badge==='success'?'good':badge==='critical'?'bad':badge==='off'?'':'warn')}>{label}</span></div>})}</section>
}
export function ThermalSetup({data}:{data:any}){
 const t=useThermal(),[v,set]=useState<any>()
 useEffect(()=>{if(t&&!v)set({url:t.url||'',ca_pem:t.tls?.ca_pem||'',pin_sha256:t.tls?.pin_sha256||'',token:'',hosts:t.hosts||{}})},[t])
 if(!t||!v)return null
 const f=fields(v,set)
 const submit=async(value:any)=>{
 await api('thermal/config',{url:value.url,tls:{ca_pem:value.ca_pem||undefined,pin_sha256:value.pin_sha256||undefined},hosts:value.hosts,token:value.token});await load();set({...value,token:''});notify(value.url?'Fan Control connected':'Fan Control removed')}
 return <Form className="card stack" submit={()=>submit(v)}><div className="between"><h2><Fan size={18}/> Rack Fan Control</h2>{t.url&&<Badge value={t.stale?'stale':'online'}/>}</div>
 <p className="muted">Shows temperatures and fans on each system. Read-only: RackPilot never shuts anything down because of them.</p>
 <div className="fields">{f('url','Address','url',{required:true,placeholder:'https://fans.example.invalid:8444'})}<label>{t.url?'New token (leave blank to keep)':'Thermal token'}<input type="password" autoComplete="new-password" value={v.token} onChange={e=>set({...v,token:e.target.value})}/></label></div>
 <label>Trusted CA (PEM) · from /ca.crt on Fan Control<textarea value={v.ca_pem} onChange={e=>set({...v,ca_pem:e.target.value})}/></label>
 <details className="advanced"><summary>Advanced</summary><div className="fields">{f('pin_sha256','Or a pinned certificate SHA-256')}</div></details>
 {t.url&&!!t.servers.length&&<fieldset className="fields"><legend>Which system is which</legend>{t.servers.map((s:any)=><label key={s.id}>{s.name}<select value={Object.keys(v.hosts).find(k=>v.hosts[k]===s.id)||''} onChange={e=>{const hosts=Object.fromEntries(Object.entries(v.hosts).filter(([,x])=>x!==s.id));if(e.target.value)hosts[e.target.value]=s.id;set({...v,hosts})}}><option value="">Not shown</option>{data.systems.map((x:any)=><option key={x.id} value={x.id}>{x.name}</option>)}</select></label>)}</fieldset>}
 {t.error&&<div className="notice warn">{t.error}</div>}
 <div className="between"><button className="primary">{t.url?'Save':'Connect'}</button>{t.url&&<button type="button" className="danger" onClick={()=>{if(confirm('Remove the connection to Fan Control?'))submit({url:'',ca_pem:'',pin_sha256:'',token:'',hosts:{}}).catch((e:any)=>notify(e.message,true))}}>Remove</button>}</div></Form>
}
