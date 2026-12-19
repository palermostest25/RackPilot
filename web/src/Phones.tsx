import {useEffect,useState} from 'react'
import {Smartphone} from 'lucide-react'
import {api,notify,type Props} from './shared'
import {Action,when} from './ui'

const releases='https://github.com/palermostest25/RackPilot/releases/latest'

function ago(ms:number){
 if(!ms)return 'never'
 const m=Math.round((Date.now()-ms)/60000)
 return m<2?'just now':m<60?m+' min ago':m<1440?Math.round(m/60)+' h ago':Math.round(m/1440)+' d ago'
}

/** Pair the iPhone/Android app and manage paired phones. */
export function Phones({data,refresh}:Props){
 const [pairing,setPairing]=useState<any>(),[left,setLeft]=useState(0)
 const phones:any[]=data.phones||[]
 useEffect(()=>{
  if(!pairing)return
  const tick=()=>{const s=Math.max(0,Math.round((Date.parse(pairing.expires)-Date.now())/1000));setLeft(s);if(!s)setPairing(undefined)}
  tick();const t=setInterval(tick,1000);return()=>clearInterval(t)
 },[pairing])
 // Close the code as soon as the phone shows up.
 useEffect(()=>{if(pairing&&phones.length>pairing.count){setPairing(undefined);notify('Phone paired')}},[phones.length])
 if(data.demo)return null
 return <section className="card stack phones">
  <div className="between"><h2><Smartphone size={18}/> Phone app</h2>{!pairing&&<Action className="primary" run={async()=>{const r=await api('phones',{action:'pair'});setPairing({...r,count:phones.length})}}>Pair a phone</Action>}</div>
  <p className="muted">Shut down early, delay or skip tonight from your phone, with an alert before each shutdown. ntfy keeps working as before. Get the app for <a href={releases} target="_blank" rel="noreferrer">iPhone or Android</a>.</p>
  {pairing&&<div className="pair">
   <img src={pairing.qr} alt="Pairing QR code" width={220} height={220}/>
   <div className="stack">
    <strong>Scan with the RackPilot app</strong>
    <span>Or enter this code in the app:</span>
    <code className="pairCode">{pairing.code}</code>
    <small>Server {pairing.url}</small>
    {pairing.pin&&<small>Certificate <code>{pairing.pin.slice(0,16).match(/.{4}/g).join(' ')}</code> (compare if you type the code by hand)</small>}
    <small>Expires in {Math.floor(left/60)}:{String(left%60).padStart(2,'0')} · works once</small>
    <div><button onClick={()=>{setPairing(undefined);refresh()}}>Done</button></div>
   </div>
  </div>}
  {phones.map(x=><div className="between item" key={x.id}>
   <div><strong>{x.name}</strong><br/><small>{x.platform==='ios'?'iPhone':'Android'} · paired {when(new Date(x.created_at).toISOString())} by {x.created_by} · seen {ago(x.last_seen)}</small></div>
   <Action className="danger" question={'Unpair '+x.name+'? It can no longer change the routine.'} run={async()=>{await api('phones',{action:'revoke',id:x.id});refresh();notify('Phone unpaired')}}>Unpair</Action>
  </div>)}
  {!phones.length&&!pairing&&<small>No phones paired.</small>}
 </section>
}
