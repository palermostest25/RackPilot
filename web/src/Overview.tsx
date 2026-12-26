import {currentState} from './routine'
import {useState,useEffect} from 'react'
import {ArrowUpRight,BatteryCharging,Clock3,PlugZap,Zap,Server,ShieldCheck,CalendarClock,Activity,Leaf} from 'lucide-react'
import {api,admin,type Props} from './shared'
import {Badge,Warnings,when} from './ui'
import {Events} from './Activity'
import {Timeline} from './Schedules'
import {ThermalCard} from './Thermal'
import {CoolerSummary} from './Climate'
function Meter({label,value,note,icon:Icon,pct}:{label:string,value:string,note:string,icon:typeof Zap,pct?:number}){
 return <div className="card meter"><div className="between"><span className="muted">{label}</span><Icon size={19}/></div><div className="stat">{value}</div><small>{note}</small>{pct!==undefined&&<div className="track"><div style={{width:Math.min(100,Math.max(0,pct))+'%'}}/></div>}</div>
}
export default function Overview({data:d}:Props){
 const [index,set]=useState(0),[report,show]=useState<any>()
 const ups=d.power?.ups||[],u=ups[index]||ups[0],valid=u?.connected&&!u.stale
 const online=d.systems.filter((x:any)=>['on','ready'].includes(currentState(d,x.id))).length
 const active=d.jobs.filter((j:any)=>['pending','running','blocked'].includes(j.state))
 const next=d.upcoming.find((o:any)=>!o.skipped)
 const s=d.schedules.find((x:any)=>x.id===next?.schedule_id)
 const tz=d.settings['general.timezone']
 const site=d.sites?.[0]
 useEffect(()=>{if(!site){show(null);return}api('insights/report?'+new URLSearchParams({site:site.id,span:'month'})).then(show,()=>show(null))},[site?.id])
 return <div className="stack">
 {active.map((j:any)=><a href="#activity" className={'between notice '+(j.state==='blocked'?'bad':'warn')} key={j.id}><strong>{j.kind} · {j.state}{j.dry_run?' · dry run':''}</strong>{j.summary||j.reason}<span>Review job →</span></a>)}
 {!d.systems.length&&admin(d)&&<a className="between notice" href="#setup">Set up your first site, UPS and systems <span>Open setup guide →</span></a>}
 {u?<><div className="between"><div className="row"><h2>{d.power.sources?.find((x:any)=>x.id===u.source_id)?.name||'UPS'} · {u.ups}</h2>
 {ups.length>1&&<select aria-label="UPS" value={index} onChange={e=>set(+e.target.value)}>{ups.map((v:any,i:number)=><option key={i} value={i}>{v.source_id} / {v.ups}</option>)}</select>}
 <span className={'badge '+(!valid?'bad':u.status.on_battery||u.status.low_battery||u.status.alarm?'warn':'good')}>{!valid?'Telemetry stale':u.status.raw||'Unknown'}</span></div>
 <small>Updated {when(u.at,tz)} · {tz}</small></div>
 <div className="metrics overviewMetrics">
 <Meter label="Power source" icon={PlugZap} value={!valid?'Unknown':u.status.on_battery?'Battery':u.status.online?'Mains':'Unknown'} note={valid&&u.input_voltage.valid?u.input_voltage.v+' V input':u.error||'Voltage unavailable'}/>
 <Meter label="Battery charge" icon={BatteryCharging} value={valid&&u.charge.valid?u.charge.v+'%':'—'} note={!valid?'No fresh reading':u.status.charging?'Charging':u.status.discharging?'Discharging':'Reported by UPS'} pct={valid&&u.charge.valid?u.charge.v:undefined}/>
 <Meter label="Runtime" icon={Clock3} value={valid&&u.runtime.valid?Math.floor(u.runtime.v/60)+' min':'—'} note="UPS estimate"/>
 <Meter label="Real power" icon={Zap} value={valid&&u.real_power.valid?Math.round(u.real_power.v)+' W':'—'} note={valid&&u.load.valid?u.load.v+'% load · '+(u.real_power_source==='reported'?'reported':'estimate'):'Load unavailable'} pct={valid&&u.load.valid?u.load.v:undefined}/>
 </div></>:<div className="notice warn">UPS telemetry unavailable. {admin(d)&&<a href="#ups">Check connections →</a>}</div>}
 <Warnings data={d}/>
 <div className="grid">
 <section className="card"><div className="between"><h2><Server size={18}/> Systems</h2><a href="#systems">Inventory <ArrowUpRight size={15}/></a></div>
 <div className="row"><div className="stat">{online} / {d.systems.length}</div><span className="muted">online</span></div>
 {d.systems.slice(0,7).map((x:any)=><div className="between item" key={x.id}><div className="row"><strong>{x.name}</strong>{(x.always_on||x.control_plane)&&<ShieldCheck aria-label="Protected" className="good" size={16}/>}<small>{x.kind.replaceAll('_',' ')}</small></div><Badge value={currentState(d,x.id)}/></div>)}
 </section>
 <div className="stack">
 <section className="card stack"><div className="between"><h2><CalendarClock size={19}/> Next action</h2><a href="#schedules">Schedules <ArrowUpRight size={15}/></a></div>
 {s?<><div><div className="row"><strong>{s.name}</strong><span className="badge">{s.armed&&d.settings['automation.armed']?'Live':'Dry run'}</span></div><div className="stat">{next.kind==='shutdown'?'Shutdown':'Startup'}</div><span className="muted">{when(next.at,tz)} · {tz}</span></div><Timeline s={s}/>{!!s.exceptions?.length&&<small>Exceptions · {s.exceptions.join(', ')}</small>}</>:<p className="muted">No upcoming actions in the next week.</p>}</section>
 <section className="card"><div className="between"><h2><Leaf size={18}/> Monthly savings</h2><a href="#energy">Energy <ArrowUpRight size={15}/></a></div>
 {report?.devices?.length?<><div className="stat">{report.tariff.currency} {report.saved_cost.toFixed(2)}</div><small>{report.saved.toFixed(1)} kWh forecast · {d.sites.length>1?site.name+' · ':''}{report.tariff.name} · {report.days} days</small></>:<p className="muted">Add running and standby watts to estimate savings.</p>}</section></div></div>
 <ThermalCard data={d}/>
 {!!d.climate?.length&&<section className="card"><div className="between"><h2>Rack cooling</h2><a href="#climate">Cooler <ArrowUpRight size={15}/></a></div><CoolerSummary data={d}/></section>}
 <section className="card"><div className="between"><h2><Activity size={19}/> Recent activity</h2><a href="#activity">All events <ArrowUpRight size={15}/></a></div><Events items={d.events.slice(0,4)}/></section></div>
}
