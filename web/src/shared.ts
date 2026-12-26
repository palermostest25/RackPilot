export type Props={data:any,refresh:()=>void}
let csrf=''
export function notify(message:string,error=false){window.dispatchEvent(new CustomEvent('toast',{detail:{message,error}}))}
export const admin=(data:any)=>['owner','admin'].includes(data.user?.role)
export const operator=(data:any)=>admin(data)||data.user?.role==='operator'
export async function api<T=any>(path:string,body?:any,retried=false,method?:string):Promise<T>{
 const r=await fetch('/api/v1/'+path.replace(/^\//,''),body===undefined?{}:{method:method||'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},body:JSON.stringify(body)})
 const value=await r.json().catch(()=>null)
 if(r.status===428&&!retried&&path!=='reauth'){
 await reauthenticate()
 return api<T>(path,body,true,method)
 }
 if(r.status===401&&path!=='login'&&path!=='setup'&&path!=='reauth')window.dispatchEvent(new Event('expired'))
 if(!r.ok)throw new Error(value?.error||r.statusText)
 if(value?.csrf)csrf=value.csrf
 return value
}
let pending:Promise<void>|undefined
function reauthenticate(){
 if(!pending)pending=new Promise<void>((resolve,reject)=>{
 const dialog=document.createElement('dialog')
 dialog.setAttribute('aria-label','Confirm your identity')
 dialog.innerHTML='<form method="dialog" class="stack"><h2>Confirm your identity</h2><label>Current password<input required type="password" autocomplete="current-password"></label><div class="row"><button value="ok" class="primary">Continue</button><button value="cancel" formnovalidate>Cancel</button></div></form>'
 document.body.append(dialog)
 dialog.onclose=()=>{
 const password=dialog.querySelector('input')!.value
 dialog.remove()
 if(dialog.returnValue!=='ok')reject(Error('Cancelled'))
 else api('reauth',{password}).then(()=>resolve(),reject)
 }
 dialog.showModal()
 }).finally(()=>{pending=undefined})
 return pending
}
