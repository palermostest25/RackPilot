import {useState} from 'react'
import {ChevronRight,Check} from 'lucide-react'
import {api,notify,type Props} from './shared'
import {Action,Form,download,fields,list} from './ui'
import {Phones} from './Phones'
function SettingsForm({data,refresh,general=false}:Props & {general?:boolean}){
 const [changes,set]=useState<any>({}),[query,search]=useState('')
 const match=(d:any)=>[d.section,d.label,d.help,d.key].join(' ').toLowerCase().includes(query.toLowerCase())
 const basic=data.schema.filter((d:any)=>(general?d.section==='General':!d.expert)&&match(d))
 const advanced=general?[]:data.schema.filter((d:any)=>d.expert&&match(d))
 const count=Object.keys(changes).length
 const renderGroups=(defs:any[])=>Array.from(new Set<string>(defs.map((d:any)=>d.section))).map(section=><section key={section} className="card"><h2>{section}</h2>{defs.filter((d:any)=>d.section===section).map((d:any)=>{
 const val=changes[d.key]??data.settings[d.key]??d.default
 const update=(v:any)=>set({...changes,[d.key]:v})
 const numeric=['int','float'].includes(d.type)
 return <div key={d.key} className="setting item"><div><label htmlFor={d.key}>{d.label}{d.unit?' ('+d.unit+')':''}</label><small>{d.help}</small></div>
 {d.type==='bool'?<input type="checkbox" id={d.key} checked={val} onChange={e=>update(e.target.checked)}/>:d.type==='enum'?<select id={d.key} value={val} onChange={e=>update(e.target.value)}>{d.options.map((o:string)=><option key={o}>{o}</option>)}</select>:<input id={d.key} type={numeric?'number':'text'} min={d.min} max={d.max} step={d.type==='float'?'any':undefined} required={numeric} value={Array.isArray(val)?val.join(', '):val} onChange={e=>update(numeric&&e.target.value!==''?e.target.valueAsNumber:e.target.value)}/>}</div>
 })}</section>)
 return <Form submit={async()=>{
 const values={...changes}
 const dangerous=data.schema.filter((d:any)=>{if(d.type==='list'&&d.key in values)values[d.key]=list(values[d.key]);return d.dangerous&&values[d.key]})
 if(dangerous.length&&prompt('Verify recovery access, protected loads, successful dry runs and tested notifications. Type ARM to enable '+dangerous.map((x:any)=>x.label).join(', '))!=='ARM')return
 await api('settings',{values,confirm:dangerous.length?'ARM':undefined});set({});refresh();notify('Settings saved')
 }}>
 {!general&&<div className="row"><input aria-label="Search settings" type="search" placeholder="Search all settings" value={query} onChange={e=>search(e.target.value)}/></div>}
 {!basic.length&&!advanced.length&&<p>No settings match this search.</p>}
 {renderGroups(basic)}
 {advanced.length>0&&<details className="advanced" open={!!query}><summary>Advanced settings ({advanced.length})</summary><div className="stack">{renderGroups(advanced)}</div></details>}
 <div className={'row '+(count?'sticky':'')}><button className="primary" disabled={!count}>Save settings{count?' ('+count+')':''}</button>{!!count&&<button type="button" onClick={()=>set({})}>Discard changes</button>}</div>
 </Form>
}
function Users({data,refresh}:Props){
 const [u,set]=useState({username:'',role:'viewer',password:''})
 const f=fields(u,set)
 if(data.demo)return <div className="notice">Account management is disabled in the demo.</div>
 return <div className="stack"><section className="card"><h2>Local accounts</h2>{data.users.map((x:any)=><div className="between item" key={x.username}><strong>{x.username}</strong><span className="badge">{x.role}</span><button onClick={()=>set({...x,password:''})}>Edit account</button>{x.role!=='owner'&&<Action className="danger" question={'Remove access for '+x.username+'?'} run={async()=>{await api('user',{username:x.username,remove:true});refresh()}}>Remove</Action>}</div>)}</section>
 <Form className="card stack" submit={async()=>{if(data.users.some((x:any)=>x.username===u.username)&&!confirm('Replace password and revoke active sessions for '+u.username+'?'))return;await api('user',u);set({username:'',role:'viewer',password:''});refresh();notify('Account saved')}}>
 <h2>Add or update an account</h2><small>Admins configure infrastructure. Operators can run power plans. Viewers have read access.</small>
 <div className="fields">{f('username','Username','text',{required:true,autoComplete:'off'})}{f('role','Role',u.username===data.user.username?['owner']:['viewer','operator','admin'],{disabled:u.username===data.user.username})}{f('password','New password (12–72 bytes)','password',{required:true,autoComplete:'new-password'})}</div>
 <div><button className="primary">Save account</button></div></Form></div>
}
function Backups({refresh}:Props){
 const [passphrase,pass]=useState(''),[file,choose]=useState<File>(),[config,edit]=useState(''),[preview,show]=useState<any>()
 return <div className="stack"><section className="card stack"><h2>Encrypted backup</h2>
 <p>Keep the passphrase offline. Save the controller master key separately for recovery of local snapshots. Validate a backup here before restoring offline with the controller stopped.</p>
 <label>Backup passphrase<input type="password" autoComplete="new-password" value={passphrase} onChange={e=>pass(e.target.value)}/></label>
 <div><Action className="primary" disabled={!passphrase} run={async()=>{const r=await api('backup',{passphrase});pass('');download('rackpilot-'+new Date().toISOString().slice(0,10)+'.backup',new Blob([Uint8Array.from(atob(r.file),c=>c.charCodeAt(0))]))}}>Download encrypted backup</Action></div>
 <label>Backup to verify<input type="file" onChange={e=>choose(e.target.files?.[0])}/></label>
 <div><Action disabled={!file||!passphrase} run={async()=>{const encoded=await new Promise<string>((resolve,reject)=>{const reader=new FileReader();reader.onload=()=>resolve(String(reader.result).split(',')[1]);reader.onerror=()=>reject(Error('Unable to read backup'));reader.readAsDataURL(file!)});await api('restore',{passphrase,file:encoded});pass('');notify('Backup validated. Controller unchanged.')}}>Validate without restoring</Action></div></section>
 <section className="card stack"><div className="between"><h2>Sanitized configuration</h2><Action run={async()=>download('rackpilot-config.json',await api('export'))}>Export configuration</Action></div>
 <p>Review network details before sharing. Enter credentials separately after import. Use <a href="#ups">UPS & outlets</a> for NUT discovery.</p>
 <label>Configuration file<input type="file" accept=".json" onChange={async e=>{show(null);edit(await e.target.files?.[0]?.text()||'')}}/></label>
 <label>Configuration JSON<textarea value={config} onChange={e=>{edit(e.target.value);show(null)}}/></label>
 <div><Action disabled={!config} run={async()=>show({config,...await api('import',{config:JSON.parse(config),apply:false})})}>Preview import</Action></div>
 {preview&&preview.config===config&&<><pre>{(preview.changes||[]).join('\n')||'No changes'}</pre><Action disabled={!preview.changes?.length} className="primary" question="Apply these configuration changes?" run={async()=>{await api('import',{config:JSON.parse(config),apply:true});show(null);edit('');refresh();notify('Configuration imported')}}>Apply import</Action></>}</section></div>
}
function Updates({data,refresh}:Props){
 const u=data.update||{},admin=['owner','admin'].includes(data.user.role)
 const last=u.last_state?`Last update ${u.last_tag}: ${u.last_state}${u.last_message?' · '+u.last_message:''}`:''
 return <section className="card stack"><h2>Updates</h2>
 <p>Running {u.version||data.version}{u.latest?` · latest release ${u.latest}`:''}{u.available?' · update available':u.latest?' · up to date':''}</p>
 {u.requested&&<p>Update to {u.latest} requested. RackPilot restarts by itself when it is installed.</p>}
 {last&&<small>{last}</small>}
 {!u.updater&&<small>Automatic install needs the Linux/PiKVM installer. With Docker, pull the new image.</small>}
 {admin&&<div className="row"><Action run={async()=>{await api('update',{action:'check'});refresh();notify('Checked for updates')}}>Check now</Action>
 {u.updater&&u.available&&!u.requested&&<Action question={`Update to ${u.latest}? RackPilot restarts for about a minute. It takes a data snapshot first and rolls back by itself if the new version does not start.`} run={async()=>{await api('update',{action:'install'});refresh();notify('Update requested')}}>Update now</Action>}</div>}
 <small>Automatic installs: {u.auto?'on':'off'} (Settings · Interface).</small></section>
}
export default function Preferences(p:Props){
 const owner=p.data.user.role==='owner'
 const tabs=['Preferences',...owner?['Users','Backups']:[],...['owner','admin'].includes(p.data.user.role)&&!p.data.demo?['Phones']:[],'Diagnostics']
 const [tab,change]=useState(tabs.includes(location.hash.split('/')[1])?location.hash.split('/')[1]:tabs[0]),[report,set]=useState<any>()
 return <div className="stack"><div className="row">{tabs.map(t=><button key={t} aria-pressed={t===tab} className={t===tab?'primary':''} onClick={()=>change(t)}>{t}</button>)}<a className="button" href="#systems/integration">Integrations</a></div>
 {tab==='Preferences'?<SettingsForm {...p}/>:tab==='Users'?<Users {...p}/>:tab==='Backups'?<Backups {...p}/>:tab==='Phones'?<Phones {...p}/>:<div className="stack"><Updates {...p}/><section className="card stack"><h2>Controller · {p.data.version}</h2><div className="row"><Action run={async()=>set(await api('diagnostics'))}>Run diagnostics</Action>{report&&<button onClick={()=>download('diagnostics.json',report)}>Download report</button>}</div>{report&&<pre>{JSON.stringify(report,null,2)}</pre>}</section></div>}</div>
}
export function Setup(p:Props){
 const steps=[
 ['settings','Controller identity','Set your timezone, private HTTPS address and currency below. Keep the network, controller and telemetry source on an always-on supply.'],
 ['energy','Energy & tariff','Confirm your electricity rate. Assign tariffs when creating sites.'],
 ['ups','UPS & power domains','Connect NUT read-only or import discovery data. Verify mains, charge and runtime. Protect the control plane from cutoff.'],
 ['systems','Sites & systems','Create sites and groups, add systems, map dependencies and test connections. Use Agents or Proxmox for guided enrollment.'],
 ['schedules','First schedule','Preview a graceful shutdown and startup. Leave arming off through a scheduled dry run.'],
 ['notifications','Phone alerts','Send a test and check your private phone connection. Confirm skip and delay controls.'],
 ['activity','Review before arming','Simulate an outage in UPS & outlets. Check activity for blocked guests, verify startup access and validate a backup. Arm each policy separately before enabling the master switch in Settings.']]
 const [done,set]=useState<string[]>(JSON.parse(localStorage.getItem('guide')||'[]'))
 return <div className="stack"><div className="notice">This checklist is saved in this browser. Completing it never enables power actions.</div>
 {steps.map(([id,title,help],i)=><section key={id} className="card stack"><div className="between"><h2>{i+1}. {title}</h2><a href={'#'+id}>Open <ChevronRight size={16}/></a></div><p>{help}</p>{!i&&<SettingsForm {...p} general/>}<label className="check"><input type="checkbox" checked={done.includes(id)} onChange={e=>{const next=e.target.checked?[...done,id]:done.filter(v=>v!==id);set(next);localStorage.setItem('guide',JSON.stringify(next))}}/>Reviewed {done.includes(id)&&<Check size={16}/>}</label></section>)}</div>
}
