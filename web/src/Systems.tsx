import {currentState} from './routine'
import {useState} from 'react'
import {Plus,ArrowRight,ChevronUp} from 'lucide-react'
import {admin,operator,api,type Props} from './shared'
import {Action,Badge,fields,options,Choices,Form,Remove,save,when,Warnings} from './ui'
import {Manual} from './Activity'
import {StartupGuidance} from './Guidance'
import {ThermalPanel,ThermalSetup} from './Thermal'
const kinds=['linux','windows','macos','proxmox_node','guest','truenas','nas','appliance','server','pikvm','wol_only','network','manual']
const integrations=['redfish','ipmi','pikvm_atx','proxmox_node','truenas','kemp']
const methods=[...integrations,'arduino_relay','proxmox_guest','agent','wol','probe','manual']
const checks=['tcp','https','http']
const labels:Record<string,string>={system:'Systems',site:'Sites',group:'Groups',integration:'Integrations'}
const systemDefaults={kind:'linux',methods:[],readiness:[],shutdown_timeout_sec:180,start_timeout_sec:600,max_attempts:1,restore_policy:'previous',watts_source:'manual'}
function MethodList({data,v,set,probes=false}:any){
 const key=probes?'readiness':'methods',items=v[key]||[]
 const update=(a:any[])=>set({...v,[key]:a})
 const [type,choose]=useState(probes?'tcp':'redfish')
 return <fieldset className="stack"><legend>{probes?'Readiness checks':'Power methods · in order'}</legend>
 <small>{probes?'Require service readiness after startup. Use host:port for targets.':'Start with observation. Verify identity and test graceful behavior before commissioning writes. Add API or BMC credentials under Integrations first.'}</small>
 {items.map((m:any,i:number)=>{
 const patch=(x:any)=>update(items.map((a:any,n:number)=>n===i?x:a))
 const param=fields(m.params||{},x=>patch({...m,params:x,commissioned:false}))
 const f=fields(m,patch)
 const roles:Record<string,string[]>={arduino_relay:['start'],agent:['observe','shutdown'],truenas:['observe','shutdown'],proxmox_node:['observe','shutdown'],wol:['start'],probe:['observe'],kemp:['shutdown']}
 return <div key={i} className="card stack"><div className="between"><strong>{i+1} · {m.type}</strong><div className="row">{i>0&&<button type="button" onClick={()=>{const a=items.slice();a.splice(i,1);a.splice(i-1,0,m);update(a)}}><ChevronUp/>Move up</button>}<button type="button" onClick={()=>update(items.filter((_:any,n:number)=>i!==n))}>Remove</button></div></div>
 {probes?<div className="fields">{f('target','Target','text',{required:true})}{f('path','Path')}{f('timeout_sec','Timeout (s)','number',{min:1,max:600})}{m.type==='https'&&f('pin_sha256','Certificate SHA-256')}</div>:<>
 <div className="fields">
 {(integrations.includes(m.type)||m.type==='proxmox_guest')&&<label>Integration<select value={m.integration_id||''} onChange={e=>patch({...m,integration_id:e.target.value,commissioned:false})}><option value="">None</option>{data.integrations.filter((x:any)=>x.type===m.type||m.type.startsWith('proxmox')&&x.type.startsWith('proxmox')).map((x:any)=><option key={x.id} value={x.id}>{x.name}</option>)}</select></label>}
 {m.type.startsWith('proxmox')&&param('node','Node name')}
 {m.type==='agent'&&param('agent_id','Approved agent ID')}
 {m.type==='arduino_relay'&&<>{param('pin','Arduino pin (2–12)')}{param('channel','Exact Relay Console label')}<small>Local Relay Console · 500 ms start pulse only after a matching shutdown.</small></>}
 {m.type==='manual'&&param('instructions','Operator instructions')}
 {m.type==='redfish'&&param('system_path','System path override')}
 {m.type==='wol'&&<>{param('mac','MAC override')}{param('broadcast','Broadcast IP')}{param('port','UDP port')}{param('repeats','Packets')}{param('relay_agent','Relay agent ID')}</>}
 {m.type==='probe'&&<>{param('type','Protocol',checks)}{param('target','Host:port','text',{required:true})}{param('path','HTTP path')}{param('pin_sha256','Certificate SHA-256')}</>}
 {['redfish','pikvm_atx'].includes(m.type)&&<label>Short power button press{param(m.type==='redfish'?'allow_push_button':'allow_soft_off','Permission',[{id:'',name:'Disabled'},{id:'true',name:'Allow after testing'}])}</label>}
 {m.type==='kemp'&&<label>REST API shutdown{param('allow_api_shutdown','Permission',[{id:'',name:'Guided manual step'},{id:'true',name:'Allow /access/shutdown after testing'}])}</label>}
 </div>
 <Choices label="Use for" items={roles[m.type]||['observe','shutdown','start']} values={m.roles} onChange={roles=>patch({...m,roles,commissioned:false})}/>
 {m.type==='kemp'&&m.params?.allow_api_shutdown!=='true'&&<small>Kemp shutdown is a guided manual step unless API shutdown is enabled after testing.</small>}
 {f('commissioned','Commissioned · I verified the target and tested the selected methods','check')}</>}
 </div>})}
 <div className="row"><select aria-label={probes?'Readiness protocol':'Method type'} value={type} onChange={e=>choose(e.target.value)}>{(probes?checks:methods).map(x=><option key={x}>{x}</option>)}</select><button type="button" onClick={()=>update([...items,probes?{type,timeout_sec:10}:{type,roles:type==='wol'||type==='arduino_relay'?['start']:type==='kemp'?['shutdown']:['observe'],params:type==='probe'?{type:'tcp'}:{}}])}><Plus/>Add {probes?'check':'method'}</button></div></fieldset>
}
function Editor({data,value,kind,done}:any){
 const [v,set]=useState(value),[secret,update]=useState('')
 const f=fields(v,set),tls=fields(v.tls||{},x=>set({...v,tls:x})),params=fields(v.params||{},x=>set({...v,params:x}))
 return <Form className="card stack" submit={async()=>{
 if(kind==='system'&&v.methods?.some((m:any)=>m.commissioned)&&!confirm('Save commissioned methods? Armed policies can issue commands to this target.'))return
 await save(kind,v,secret||undefined);done()
 }}>
 <div className="between"><h2>{v.id?'Edit':'Add'} {kind}</h2><button type="button" onClick={done}>Cancel</button></div>
 <div className="fields">{f('name','Name','text',{required:true,maxLength:80})}
 {kind==='system'&&<>{f('kind','Platform',kinds)}{f('host','Hostname or IP')}</>}
 {['site','group'].includes(kind)&&f('max_parallel','Parallel limit','number',{min:0,max:50})}
 {kind==='group'&&f('description','Description')}
 {kind==='site'&&<>{f('timezone','Timezone','text',{placeholder:data.settings['general.timezone']})}{f('tariff_id','Tariff',options(data.insights?.tariffs||[]))}</>}
 </div>
 {kind==='site'&&<details className="advanced"><summary>Advanced</summary><div className="fields">{f('wol_broadcast','WoL broadcast IP')}{f('wol_relay_agent_id','WoL relay agent ID')}{f('colocation','Colocation','check')}</div></details>}
 {kind==='integration'&&<>
 <p className="muted">Use a dedicated least-privilege identity. Enter HTTPS endpoints except for IPMI, which uses a hostname or IP address. For Proxmox use user@realm!token and the token secret. For TrueNAS use an API key.</p>
 <div className="fields">{f('type','Adapter',integrations,{disabled:!!v.id})}{f('endpoint','Endpoint','text',{required:true,disabled:!!v.has_secret})}{f('username','Username or token ID')}
 <label>{v.has_secret?'New credential to rotate (leave blank to keep)':'Credential'}<input type="password" autoComplete="new-password" value={secret} onChange={e=>update(e.target.value)}/></label></div>
 <details className="advanced"><summary>Advanced</summary><div className="fields">{f('site_id','Site',options(data.sites))}
 {v.type==='ipmi'?<>{params('cipher_suite','Cipher suite')}{params('guid_sha256','Optional SHA-256 of ipmitool mc guid output')}{params('privilege','Privilege',['','USER','OPERATOR','ADMINISTRATOR'])}</>:<>{tls('pin_sha256','Pinned certificate SHA-256')}{tls('server_name','TLS server name')}<label>Trusted CA (PEM)<textarea value={v.tls?.ca_pem||''} onChange={e=>set({...v,tls:{...v.tls,ca_pem:e.target.value}})}/></label></>}</div></details>
 </>}
 {kind==='system'&&<>
 {v.kind==='guest'&&<div className="fields">{f('parent_id','Parent node',options(data.systems.filter((x:any)=>x.kind==='proxmox_node')),{required:true})}{f('guest_type','Guest type',[{id:'',name:'Choose'},'qemu','lxc'],{required:true})}{f('vmid','VMID','number',{required:true,min:1})}</div>}
 <MethodList data={data} v={v} set={set}/>
 <details className="advanced"><summary>Advanced</summary><div className="stack">
 <div className="fields">{f('site_id','Site',options(data.sites))}{f('domain_id','Power domain',options(data.domains))}{f('os','Operating system')}{f('macs','MAC addresses','list')}{f('tags','Tags','list')}{f('notes','Notes')}</div>
 <div className="grid"><Choices label="Groups" values={v.group_ids} items={data.groups} onChange={group_ids=>set({...v,group_ids})}/><Choices label="Physical feeds" values={v.outlet_ids} items={data.outlets} onChange={outlet_ids=>set({...v,outlet_ids})}/></div>
 <Choices label="Depends on · starts after these systems" values={v.depends_on} items={data.systems.filter((x:any)=>x.id!==v.id)} onChange={depends_on=>set({...v,depends_on})}/>
 <fieldset className="stack"><legend>Protection & maintenance</legend><small>Mark the controller, network path and NUT source as always on and part of the control plane.</small><div className="fields">{f('always_on','Always on','check')}{f('control_plane','Control plane','check')}{f('critical','Critical','check')}{f('maintenance','Maintenance hold','check')}{f('schedule_excluded','Exclude from schedules','check')}{f('paused_until','Pause until (browser time)','datetime-local')}</div></fieldset>
 <MethodList data={data} v={v} set={set} probes/>
 <fieldset className="fields"><legend>Timing & recovery</legend>
 {f('shutdown_timeout_sec','Shutdown timeout (s)','number',{min:10,max:7200,required:true})}{f('start_timeout_sec','Startup timeout (s)','number',{min:10,max:7200,required:true})}{f('max_attempts','Attempts (1–5)','number',{min:1,max:5,required:true})}{f('priority','Priority · lower sheds first','number')}{f('start_stage','Startup stage','number',{min:0})}{f('start_delay_sec','Startup delay (s)','number',{min:0})}{f('restore_policy','Restore policy',['previous','always','never'])}</fieldset>
 <fieldset className="fields"><legend>Energy profile</legend>{f('watts_on','Running (W)','number',{min:0,max:20000,step:'any'})}{f('watts_standby','Standby (W)','number',{min:0,max:20000,step:'any'})}{f('watts_source','Source',['manual','estimate','measured','device'])}</fieldset>
 </div></details>
 </>}
 <div className="between"><button className="primary">Save {kind}</button><Remove value={v} kind={kind} done={done}/></div></Form>
}
function Detail({data,refresh,x}:Props&{x:any}){
 const [result,set]=useState<any>()
 const o=data.observations[x.id]
 const history=data.jobs.flatMap((j:any)=>j.steps||[]).filter((s:any)=>s.system_id===x.id)
 return <details><summary>{x.name}</summary><div className="stack">{[x.host,x.os,x.notes].some(Boolean)&&<small>{[x.host,x.os,x.notes].filter(Boolean).join(' · ')}</small>}<div>{o?.summary} · {when(o?.at)} {o?.trusted?'· trusted':'· unverified'}</div>
 {o?.evidence?.map((e:any,i:number)=><div key={i}>{e.source} · {e.state} · {e.detail}</div>)}
 {x.methods?.map((m:any,i:number)=><div key={i}>{m.type} · {m.roles?.join(', ')} · {m.commissioned?'commissioned':'uncommissioned'}</div>)}
 {operator(data)&&!!x.methods?.length&&<Action run={async()=>{set(await api('test',{id:x.id}));refresh()}}>Test connection</Action>}
 {result?.map((r:any,i:number)=><div key={i}><Badge value={r.ok?'success':'failed'}/> {r.message} {r.identity} {r.version}{r.capabilities?.map((c:any,n:number)=><div key={n}>{c.name} · {c.supported?'supported':'unavailable'} · {c.detail}</div>)}{r.warnings?.join(' · ')}</div>)}
 <ThermalPanel data={data} system={x}/><StartupGuidance system={x}/><strong>Recent actions</strong>{history.slice(0,5).map((s:any,i:number)=><div key={i}>{when(s.updated_at)} · {s.action} · {s.state} {s.last_error}</div>)}{!history.length&&<small>No recorded actions</small>}</div></details>
}
export default function Systems(p:Props){
 const {data,refresh}=p
 const [kind,tab]=useState(location.hash==='#systems/integration'?'integration':'system'),[editing,edit]=useState<any>(),[q,search]=useState(''),[site,place]=useState(''),[group,filter]=useState(''),[ids,select]=useState<string[]>([])
 const systems=kind==='system'
 const rows=data[kind+'s'].filter((x:any)=>(!systems||(!site||site===x.site_id)&&(!group||x.group_ids?.includes(group)))&&[x.name,x.host,x.kind,x.os,x.endpoint,x.tags,currentState(data,x.id)].join(' ').toLowerCase().includes(q.toLowerCase()))
 const name=(k:string,id:string)=>data[k].find((x:any)=>x.id===id)?.name||id||'—'
 if(editing)return <Editor data={data} kind={kind} value={editing} done={()=>{edit(null);refresh();select([])}}/>
 return <div className="stack">
 <div className="between"><div className="row">{Object.entries(labels).map(([k,l])=><button key={k} aria-pressed={kind===k} className={kind===k?'primary':''} onClick={()=>{tab(k);search('');select([])}}>{l}</button>)}</div>{admin(data)&&<button onClick={()=>edit(systems?systemDefaults:kind==='integration'?{type:'redfish'}:{max_parallel:1})}><Plus/>Add {kind}</button>}</div>
 {systems&&admin(data)&&<div className="row"><a href="#agents">Enroll an agent →</a><a href="#proxmox">Import Proxmox →</a></div>}
 <div className="row"><input type="search" placeholder={'Search '+labels[kind].toLowerCase()} aria-label="Search inventory" value={q} onChange={e=>search(e.target.value)}/>{systems&&<>
 <select aria-label="Filter site" value={site} onChange={e=>place(e.target.value)}><option value="">All sites</option>{data.sites.map((x:any)=><option key={x.id} value={x.id}>{x.name}</option>)}</select>
 <select aria-label="Filter group" value={group} onChange={e=>filter(e.target.value)}><option value="">All groups</option>{data.groups.map((x:any)=><option key={x.id} value={x.id}>{x.name}</option>)}</select></>}</div>
 {systems&&ids.length>0&&<><div className="row">{ids.map(id=><button key={id} onClick={()=>select(ids.filter(i=>i!==id))}>{name('systems',id)} ×</button>)}<button onClick={()=>select([])}>Clear selection</button></div><Manual key={ids.join(',')} {...p} systems={ids}/></>}
 <section className="card scroll">{!rows.length?<p>No matching {labels[kind].toLowerCase()}.</p>:<table><thead><tr>{systems&&operator(data)&&<th><input type="checkbox" aria-label="Select visible" checked={rows.every((x:any)=>ids.includes(x.id))} onChange={e=>select(e.target.checked?rows.map((x:any)=>x.id):[])}/></th>}<th>Name</th>{systems?<><th>Observed</th><th>Site / domain</th><th>Policy</th></>:<th>Details</th>}{admin(data)&&<th>Manage</th>}</tr></thead><tbody>
 {rows.map((x:any)=><tr key={x.id}>{systems&&operator(data)&&<td><input type="checkbox" aria-label={'Select '+x.name} checked={ids.includes(x.id)} onChange={e=>select(e.target.checked?[...ids,x.id]:ids.filter(id=>id!==x.id))}/></td>}
 <td>{systems?<><Detail {...p} x={x}/><small>{x.kind} · {x.host||x.os||'No host'}</small></>:x.name}</td>
 {systems?<><td><Badge value={currentState(data,x.id)}/></td><td>{name('sites',x.site_id)}<br/><small>{name('domains',x.domain_id)}</small></td><td>{x.always_on||x.control_plane?'Protected':x.maintenance?'Maintenance':x.schedule_excluded?'Excluded':Date.parse(x.paused_until)>Date.now()?'Paused':'Managed'}</td></>:<td>{[x.description,x.timezone,x.type,x.endpoint,x.status,x.last_error].filter(Boolean).join(' · ')}</td>}
 {admin(data)&&<td><button className="small" onClick={()=>edit(x)}>Edit</button></td>}</tr>)}</tbody></table>}</section>
 {kind==='integration'&&admin(data)&&!data.demo&&<ThermalSetup data={data}/>}
 {systems&&<><Warnings data={data}/><section className="card"><h2>Startup dependencies</h2><small>Prerequisites start first and shut down last.</small>{rows.map((x:any)=><div className="row item" key={x.id}>{[...new Set<string>([...(x.depends_on||[]),x.parent_id].filter(Boolean))].map(id=><span className="badge" key={id}>{name('systems',id)}</span>)}{!x.depends_on?.length&&!x.parent_id&&<small>Independent</small>}<ArrowRight size={15}/><strong>{x.name}</strong></div>)}</section></>}
 </div>
}
