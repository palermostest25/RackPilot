import {createRoot} from 'react-dom/client'
import {useEffect,useState,useCallback,useRef} from 'react'
import {Timer,Plus,Moon,LayoutDashboard,Server,Boxes,PlugZap,CalendarClock,Activity,Bell,ChartNoAxesCombined,Settings,MonitorCog,ListChecks,Menu,X,LogOut,Layers3,ShieldCheck,RefreshCw,OctagonPause} from 'lucide-react'
import {api,notify,admin,operator,type Props} from './shared'
import {Form,Action} from './ui'
import TestRun from "./TestRun"
import Simple,{AddHost} from './Simple'
import Overview from './Overview'
import Systems from './Systems'
import Schedules from './Schedules'
import ActivityPage from './Activity'
import Preferences,{Setup} from './Preferences'
import Fleet from './Fleet'
import Power from './Power'
import Insights from './Insights'
import './style.css'

const pages:Record<string,[string,typeof Menu,boolean?]>={
 simple:['Night routine',Moon,true],add:['Add host',Plus,true],'test-run':['Test run',Timer,true],overview:['Overview',LayoutDashboard], systems:['Systems',Server],ups:['UPS & outlets',PlugZap,true],proxmox:['Proxmox',Boxes,true],agents:['Agents',MonitorCog,true],
 schedules:['Schedules',CalendarClock],activity:['Activity',Activity],energy:['Energy',ChartNoAxesCombined],notifications:['Notifications',Bell],
 settings:['Settings',Settings,true],setup:['Setup guide',ListChecks,true]}
function Brand({name='RackPilot'}:{name?:string}){return <div className="brand"><span className="mark"><Layers3 size={22} strokeWidth={2.5}/></span>{name}</div>}
function Login({setup,ready}:{setup:boolean,ready:(s:any)=>void}){
 const [credentials,set]=useState({username:'',password:'',token:''})
 return <div className="auth stack"><Brand/><Form className="card stack" submit={async()=>{const s=await api(setup?'setup':'login',credentials);if(setup)location.hash='setup';ready(s)}}>
 <h1>{setup?'Create owner account':'Sign in'}</h1>
 {setup&&<><p className="muted">Use a private connection with trusted HTTPS. Use the one-time setup token and a 12–72 byte password.</p><label>Setup token<input required type="password" autoComplete="off" onChange={e=>set({...credentials,token:e.target.value})}/></label></>}
 <label>Username<input required autoComplete="username" onChange={e=>set({...credentials,username:e.target.value})}/></label>
 <label>Password<input required type="password" autoComplete={setup?'new-password':'current-password'} onChange={e=>set({...credentials,password:e.target.value})}/></label>
 <button className="primary">{setup?'Create account':'Sign in'}</button>
 </Form><div className="row muted"><ShieldCheck size={16}/>Local controller authentication</div></div>
}
function Toast(){
 const [msg,set]=useState<any>()
 useEffect(()=>{let timer:number;const show=(e:any)=>{set(e.detail);clearTimeout(timer);timer=window.setTimeout(()=>set(null),e.detail.error?12000:4500)}
 window.addEventListener('toast',show);return ()=>{window.removeEventListener('toast',show);clearTimeout(timer)}},[])
 return msg?<button className={'toast notice '+(msg.error?'bad':'good')} role="alert" onClick={()=>set(null)}>{msg.message}<X size={15}/></button>:null
}
function Page(p:Props & {page:string}){
 switch(p.page){
 case 'test-run':return <TestRun {...p}/>
 case 'simple':return <Simple {...p}/>
 case 'add':return <AddHost {...p}/>
 case 'setup':return <Setup {...p}/>
 case 'settings':return <Preferences {...p}/>
 case 'systems':return <Systems {...p}/>
 case 'schedules':return <Schedules {...p}/>
 case 'activity':return <ActivityPage {...p}/>
 case 'ups':return <Power {...p}/>
 case 'agents':case 'proxmox':return <Fleet {...p}/>
 case 'energy':case 'notifications':return <Insights {...p}/>
 default:return <Overview {...p}/>
 }
}
function App(){
 const [session,ready]=useState<any>(),[data,set]=useState<any>(),[error,fail]=useState(''),[hash,route]=useState(location.hash),[menu,open]=useState(false),[pref,theme]=useState(localStorage.getItem('theme'))
 const name=data?.settings?.['general.display_name']||'RackPilot',mode=pref||data?.settings?.['ui.default_theme']||'system'
 const request=useRef(0)
 const refresh=useCallback(async()=>{
 const id=++request.current
 try{const s=await api('state');if(id!==request.current)return
 for(const k of ['systems','domains','outlets','integrations','sites','groups','events','jobs','schedules','schema','users','warnings','upcoming'])s[k]??=[]
 s.observations??={};s.settings??={}
 set(s);fail('')
 }catch(e:any){if(id===request.current)fail(e.message)}
 },[])
 useEffect(()=>{api('session').then(ready,e=>fail(e.message))
 function navigate(){route(location.hash);open(false);window.scrollTo(0,0)}
 function expired(){request.current++;set(null);ready({});notify('Session expired. Sign in again.',true)}
 function close(e:KeyboardEvent){if(e.key==='Escape')open(false)}
 window.addEventListener('expired',expired);window.addEventListener('hashchange',navigate);window.addEventListener('keydown',close)
 return ()=>{window.removeEventListener('expired',expired);window.removeEventListener('hashchange',navigate);window.removeEventListener('keydown',close)}},[])
 useEffect(()=>{if(!session?.user)return
 refresh()
 const stream=new EventSource('/api/v1/stream')
 let timer:number|undefined
 stream.onmessage=()=>{timer??=window.setTimeout(()=>{timer=undefined;refresh()},600)}
 const interval=setInterval(()=>{if(!document.hidden)refresh()},30000)
 return ()=>{stream.close();clearInterval(interval);clearTimeout(timer)}
 },[refresh,session])
 useEffect(()=>{const scheme=matchMedia('(prefers-color-scheme: dark)')
 const apply=()=>{document.documentElement.dataset.theme=mode==='system'?(scheme.matches?'dark':'light'):mode};apply();scheme.addEventListener('change',apply);return()=>scheme.removeEventListener('change',apply)},[mode])
 const key=hash.slice(1).split(/[/?]/)[0]|| (localStorage.getItem('view')==='expert'?'overview':'simple'),page=Object.hasOwn(pages,key)&&(!pages[key][2]||admin(data||{}))?key:'overview'
 useEffect(()=>{document.title=pages[page][0]+' · '+name;document.getElementById('title')?.focus({preventScroll:true})},[page,name])
 if(session&&!session.user)return <Login setup={session.setup} ready={ready}/>
 if(!data)return <div className="auth stack"><Brand/>{error?<><p role="alert">{error}</p><button onClick={()=>location.reload()}>Reconnect</button></>:'Connecting to controller…'}</div>
 const armed=data.settings['automation.armed']
 const simple=page==='simple'||page==='add'||page==='test-run'
 const switchView=(simple:boolean)=>{localStorage.setItem('view',simple?'simple':'expert');location.hash=simple?'simple':'overview';open(false)}
 return <>
 {menu&&<div className="shade" onClick={()=>open(false)}/>}
 <aside className={menu?'open':''}><Brand name={name}/><button className="mobileClose" onClick={()=>open(false)}>Close menu</button>
 <nav>{Object.entries(pages).filter(([id])=>simple?['simple','add','test-run','activity'].includes(id):id!=='simple').map(([id,[label,Icon,restricted]])=>restricted&&!admin(data)?null:<div key={id}>{!simple&&['overview','schedules','settings'].includes(id)&&<div className="eyebrow">{{overview:'Infrastructure',schedules:'Operations',settings:'Controller'}[id]}</div>}<a href={'#'+id} onClick={()=>open(false)} aria-current={id===page?'page':undefined}><Icon/>{label}</a></div>)}</nav>
 <div className="account between"><div><strong>{data.user.username}</strong><br/><small>{data.user.role} · {data.version}</small></div>{!data.demo&&<Action run={async()=>{await api('logout',{});location.reload()}}><LogOut aria-label="Sign out"/></Action>}</div></aside>
 <main><header className="topbar between"><div className="row"><button className="mobile small" aria-label="Open menu" onClick={()=>open(true)}><Menu/></button>
 <span className={'badge '+(armed?'warn':'good')}><ShieldCheck size={14}/>{armed?'Automation armed':'Monitor mode'}</span>
 {data.demo&&<span className="badge warn">Demo<span className="wide"> · simulated</span></span>}</div>
 {admin(data)&&<div className="viewTabs" role="group" aria-label="View"><button aria-pressed={simple} onClick={()=>switchView(true)}>Simple</button><button aria-pressed={!simple} onClick={()=>switchView(false)}>Expert</button></div>}
 <div className="row"><span className="muted wide">{data.settings['general.timezone']}</span><select aria-label="Theme" value={mode} onChange={e=>{localStorage.setItem('theme',e.target.value);theme(e.target.value)}}><option value="system">System</option><option value="dark">Dark</option><option value="light">Light</option></select><button className="small" aria-label="Refresh" onClick={refresh}><RefreshCw/></button></div></header>
 <div className="content stack"><div className="between"><h1 id="title" tabIndex={-1}>{pages[page][0]}</h1>
 {operator(data)&&<Action question="Disarm automation and stop new actions? Commands already sent cannot be undone." run={async()=>{await api('emergency',{});refresh();notify('Emergency stop requested')}} className="small danger"><OctagonPause/>Emergency stop</Action>}</div>
 {error&&<div role="alert" className="notice bad">Refresh failed. Displaying previous data. {error}</div>}
 <Page key={page} page={page} data={data} refresh={refresh}/></div></main></>
}
createRoot(document.getElementById('root')!).render(<><App/><Toast/></>)
