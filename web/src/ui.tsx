import {useState,type ReactNode} from 'react'
import {api,notify} from './shared'
export function when(input:string,timezone?:string){if(!input||input.startsWith('0001'))return '—';return new Date(input).toLocaleString('en-AU',{timeZone:timezone,month:'short',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false})}
export function list(v:string){return v.split(/[,\n]/).map(s=>s.trim()).filter(Boolean)}
export function download(name:string,value:any){const a=document.createElement('a');a.href=URL.createObjectURL(value instanceof Blob?value:new Blob([JSON.stringify(value,null,2)],{type:'application/json'}));a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(a.href),2000)}
export function Badge({value='unknown'}:{value?:string}){return <span className={'badge '+(['on','ready','done','completed','online','info','success'].includes(value)?'good':['blocked','failed','error','critical','unreachable'].includes(value)?'bad':['off','noop','cancelled','simulated'].includes(value)?'':'warn')}>{value.replaceAll('_',' ')}</span>}
export function Action({run,children,className,disabled,question}:{run:()=>Promise<any>,children:ReactNode,className?:string,disabled?:boolean,question?:string}){
 const [busy,set]=useState(false)
 return <button type="button" disabled={busy||disabled} className={className} onClick={async()=>{if(question&&!confirm(question))return;set(true);try{await run()}catch(e:any){notify(e.message,true)}finally{set(false)}}}>{busy?'Working…':children}</button>
}
export function Form({submit,children,className='stack'}:{submit:()=>Promise<any>,children:ReactNode,className?:string}){
 const [busy,set]=useState(false),[error,fail]=useState('')
 return <form className={className} aria-busy={busy} onSubmit={async e=>{e.preventDefault();if(busy)return;set(true);fail('');try{await submit()}catch(e:any){fail(e.message)}finally{set(false)}}}>{children}{error&&<div role="alert" className="notice bad full">{error}</div>}</form>
}
export function Choices({label,items,values=[],onChange}:{label:string,items:any[],values?:string[],onChange:(v:string[])=>void}){return <fieldset><legend>{label}</legend><div className="row">{items.map(x=>{const id=x.id??x;return <label key={id} className="check"><input type="checkbox" checked={values?.includes(id)??false} onChange={e=>onChange(e.target.checked?[...values||[],id]:values.filter(i=>i!==id))}/>{x.name??id}</label>})}{!items.length&&<small>None configured</small>}</div></fieldset>}
export function fields(value:any,set:(v:any)=>void){
 return (key:string,label:string,type:any='text',opts:any={})=>{
 const v=value[key],change=(x:any)=>set({...value,[key]:x})
 if(type==='check')return <label className="check" key={key}><input type="checkbox" checked={!!v} onChange={e=>change(e.target.checked)} {...opts}/>{label}</label>
 if(Array.isArray(type))return <label key={key}>{label}<select value={v??''} onChange={e=>change(e.target.value)} {...opts}>{type.map(x=><option key={x.id??x} value={x.id??x}>{x.name??x}</option>)}</select></label>
 if(type==='datetime-local')return <label key={key}>{label}<input type={type} value={v?new Date(Date.parse(v)-new Date(v).getTimezoneOffset()*60000).toISOString().slice(0,16):''} onChange={e=>change(e.target.value?new Date(e.target.value).toISOString():null)}/></label>
 if(type==='list')return <label key={key}>{label}<input defaultValue={v?.join(', ')} onChange={e=>change(list(e.target.value))} placeholder="Comma separated"/></label>
 return <label key={key}>{label}<input type={type} value={v??''} onChange={e=>change(type==='number'&&e.target.value!==''?e.target.valueAsNumber:e.target.value)} {...opts}/></label>
 }
}
export function options(items:any[]){return [{id:'',name:'None'},...items]}
export function Warnings({data}:{data:any}){return data.warnings.map((w:any,i:number)=><div key={i} className={'notice '+(w.severity==='error'?'bad':'warn')}>{w.message}</div>)}
export async function save(kind:string,value:any,secret?:string){
 const armed=value.armed||value.outage_armed||value.cut_enabled
 if(armed&&prompt('This enables automatic power actions when the master switch is on. Type ARM to confirm.')!=='ARM')throw Error('Arming cancelled.')
 const saved=await api('save',{kind,value,secret,confirm:armed?'ARM':undefined});notify('Saved '+value.name);return saved
}
export function Remove({kind,value,done}:{kind:string,value:any,done:()=>void}){return value.id?<Action className="danger" question={'Delete '+value.name+'? Check dependent schedules and systems first.'} run={async()=>{await api('delete',{kind,id:value.id});done()}}>Delete</Action>:null}
