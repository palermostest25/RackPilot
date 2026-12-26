import { expect, test, type Page } from "@playwright/test";

const pages: [string, string][] = [
  ["overview", "Overview"],
  ["outage", "Power outage"],
  ["climate", "Cooler"],
  ["phones", "Phone app"],
  ["systems", "Systems"],
  ["ups", "UPS & outlets"],
  ["proxmox", "Proxmox"],
  ["agents", "Agents"],
  ["schedules", "Schedules"],
  ["activity", "Activity"],
  ["energy", "Energy"],
  ["notifications", "Notifications"],
  ["settings", "Settings"],
  ["setup", "Setup guide"],
];

function watch(page: Page) {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => {
    if (m.type() === "error") errors.push(m.text());
  });
  page.on("response", (r) => {
    if (r.status() >= 400) errors.push(`${r.status()} ${r.url()}`);
  });
  return errors;
}

test("every screen renders without errors or horizontal overflow", async ({ page }) => {
  const errors = watch(page);
  for (const [hash, title] of pages) {
    await page.goto("/#" + hash);
    await expect(page.locator("h1")).toHaveText(title);
    const width = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(width, `${hash} overflows`).toBeLessThanOrEqual(page.viewportSize()!.width);
  }
  expect(errors).toEqual([]);
});

test("demo starts in monitor mode with simulated data labelled", async ({ page }) => {
  await page.goto("/#overview");
  await expect(page.getByText("Monitor mode")).toBeVisible();
  await expect(page.locator("header .badge", { hasText: "Demo" })).toBeVisible();
  await expect(page.getByRole("heading", { name: /Systems/ })).toBeVisible();
  await expect(page.getByText(/UPS telemetry is stale \(last good 0001/)).toHaveCount(0);
});

test("dry-run shutdown plan from the inventory issues no live command", async ({ page }) => {
  page.on("dialog", (d) => d.dismiss());
  await page.goto("/#systems");
  const row = page.locator("tr", { hasText: "Build runner" });
  await row.getByRole("checkbox").check();
  await page.getByRole("button", { name: "Preview plan" }).click();
  await expect(page.getByText(/Plan · shutdown/)).toBeVisible();
  await expect(page.getByRole("button", { name: /Simulate shutdown now/ })).toBeDisabled();
  await page.getByRole("button", { name: "Run dry test" }).click();
  await expect(page).toHaveURL(/#activity/);
  await expect(page.getByText(/shutdown · dry run/).first()).toBeVisible();
});

test("arming requires typing ARM, then the header shows it", async ({ page }) => {
  await page.goto("/#settings");
  const arm = page.getByRole("checkbox", { name: /Automation master switch/ });
  await arm.check();
  let asked = "";
  page.once("dialog", (d) => {
    asked = d.message();
    d.accept("nope");
  });
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect.poll(() => asked).toContain("Type ARM");
  await expect(page.locator("header .badge", { hasText: "Monitor mode" })).toBeVisible();
  page.once("dialog", (d) => d.accept("ARM"));
  await page.getByRole("button", { name: "Save settings" }).click();
  await expect(page.locator("header .badge", { hasText: "Automation armed" })).toBeVisible();
  // Emergency stop disarms immediately.
  page.once("dialog", (d) => d.accept());
  await page.getByRole("button", { name: "Emergency stop" }).click();
  await expect(page.locator("header .badge", { hasText: "Monitor mode" })).toBeVisible();
});

test("startup guidance renders validated Wake-on-LAN commands", async ({ page }) => {
  await page.goto("/#systems");
  const row = page.locator("tr", { hasText: "Compute 01" });
  await row.locator("summary", { hasText: "Compute 01" }).click();
  await row.getByText(/Startup guidance/).click();
  const nic = row.getByLabel("Interface name");
  await nic.fill("eno1; rm");
  await expect(row.getByText(/Use letters, digits/)).toBeVisible();
  await expect(row.locator("pre", { hasText: "ethtool" })).toHaveCount(0);
  await nic.fill("eno1");
  await expect(row.locator("pre", { hasText: "sudo ethtool -s eno1 wol g" })).toBeVisible();
  await expect(row.locator("pre", { hasText: "post-up /usr/sbin/ethtool -s eno1 wol g" })).toBeVisible();
  await expect(row.getByText(/AC-loss restore runs only when AC power/)).toBeVisible();
});

test("a Tapo smart plug can be connected as an outlet", async ({ page }) => {
  const errors = watch(page);
  await page.goto("/#ups");
  await page.getByRole("button", { name: "Add outlet" }).click();
  const form = page.locator("section", { hasText: "Map outlet, bank or smart plug" });
  await form.getByLabel("Outlet name").fill("Night strip");
  const domain = form.getByLabel("Power domain");
  await domain.selectOption({ index: 1 });
  await form.getByLabel("Physical feed").selectOption("plug:tapo");
  await form.getByLabel("Plug IP address").fill("192.0.2.50");
  await form.getByLabel("Tapo account email").fill("owner@example.invalid");
  await form.getByLabel("Tapo account password").fill("demo-password");
  await expect(form.getByLabel(/Cut this many minutes/)).toHaveValue("10");
  await form.getByRole("button", { name: "Save and connect" }).click();
  await expect(page.getByText(/Connected P110M/)).toBeVisible();
  await expect(page.locator("div.between", { hasText: "Night strip" }).getByText(/P110M · on/).first()).toBeVisible();
  expect(errors).toEqual([]);
});

test("Simple and Expert views, guided host setup", async ({page})=>{
  const errors=watch(page)
  await page.goto("/")
  await expect(page.locator("h1")).toHaveText("Night routine")
  await page.getByRole("button",{name:"Expert",exact:true}).click()
  await expect(page.locator("h1")).toHaveText("Overview")
  await page.goto("/")
  await expect(page.locator("h1")).toHaveText("Overview")
  await page.getByRole("button",{name:"Simple",exact:true}).click()
  await page.getByRole("link",{name:"Add host",exact:true}).last().click()
  await page.getByRole("button",{name:"Windows",exact:true}).click()
  await expect(page.getByText(/No SSH password needed/)).toBeVisible()
  await page.getByLabel("Host name").fill("Office "+test.info().project.name)
  await page.locator("details.advanced > summary", { hasText: "Advanced" }).click()
  await page.getByLabel("Powered by").selectOption("")
  await page.getByRole("button",{name:/Save host and get installer/}).click()
  await expect(page.getByText(/Elevated 64-bit PowerShell/)).toBeVisible()
  await expect(page.getByRole("button",{name:/Generate installer/})).toBeDisabled()
  await page.locator("details.advanced > summary", { hasText: "Advanced" }).click()
  await expect(page.getByLabel("Architecture")).toBeVisible()
  expect(errors).toEqual([])
})

test("review nightly strip and require explicit confirmation",async({page})=>{
  const errors=watch(page)
  await page.goto("/#simple")
  await expect(page.locator("h1")).toHaveText("Night routine")
  await page.evaluate(async()=>{
    const {csrf}=await (await fetch("/api/v1/session")).json()
    const state=await (await fetch("/api/v1/state")).json()
    if(state.outlets.length)return
    const post=async(path:string,body:any)=>(await fetch("/api/v1/"+path,{method:"POST",headers:{"Content-Type":"application/json","X-CSRF-Token":csrf},body:JSON.stringify(body)})).json()
    const o=await post("save",{kind:"outlet",value:{name:"Routine strip",source:"tapo",domain_id:"rack",always_on:true,host:"192.0.2.6",unverified_grace_min:10}})
    await post("power/plug",{plug:{id:o.id,source:o.source,host:o.host,username:"demo@example.invalid",password:"simulated"}})
  })
  await page.reload()
  await page.getByLabel("Restore power",{exact:true}).fill("06:00")
  for(const name of [/Compute 01/,/Archive/]){
    const c=page.getByRole("checkbox",{name})
    if(!await c.isChecked())await c.check()
  }
  await page.getByLabel(/Also protect/).check()
  await page.getByRole("button",{name:"Review routine"}).click()
  await expect(page.getByText(/Before you enable/)).toBeVisible()
  await expect(page.getByRole("button",{name:"Enable routine"})).toBeDisabled()
  await expect(page.getByText(/Connection and plan checks passed/)).toBeVisible()
  expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
  expect(errors).toEqual([])
})

test("service tokens support RackLume and Home Assistant scopes",async({page})=>{
  const errors=watch(page)
  const created:any[]=[]
  let tokens:any[]=[]
  await page.route("**/api/v1/state",async route=>{
    const response=await route.fetch()
    const data=await response.json()
    data.demo=false
    data.tokens=tokens
    await route.fulfill({response,json:data})
  })
  await page.route("**/api/v1/tokens",async route=>{
    const body=route.request().postDataJSON()
    created.push(body)
    if(body.action==="create"){
      const item={id:"tok_ha_1",name:body.name,scope:body.scope,created_at:Date.now(),created_by:"owner",last_seen:0}
      tokens=[item,...tokens]
      await route.fulfill({json:{token:"rp_test_token_value",item}})
      return
    }
    if(body.action==="revoke"){
      tokens=tokens.filter(t=>t.id!==body.id)
      await route.fulfill({json:{ok:true}})
      return
    }
    await route.fulfill({json:{ok:true}})
  })
  page.on("dialog",d=>d.accept())
  await page.goto("/#climate")
  const box=page.getByLabel("Service tokens")
  await expect(box).toBeVisible()
  await box.getByLabel("Service token for").selectOption("home-assistant")
  await expect(box.getByLabel("Service token name")).toHaveAttribute("placeholder","Home Assistant")
  await box.getByRole("button",{name:"Create token"}).click()
  await expect(box.getByText("rp_test_token_value")).toBeVisible()
  await expect(box.getByText("home-assistant",{exact:true})).toBeVisible()
  expect(created[0]).toEqual({action:"create",name:"Home Assistant",scope:"home-assistant"})
  await box.getByRole("button",{name:"Revoke"}).click()
  await expect(box.getByText("No service tokens created.")).toBeVisible()
  expect(created[1]).toEqual({action:"revoke",id:"tok_ha_1"})
  expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
  expect(errors).toEqual([])
})

test("test run menu explains the real outage and refuses an unarmed test",async({page})=>{
 const errors=watch(page)
 await page.goto("/#simple")
 if(test.info().project.name==="phone")await page.getByRole("button",{name:"Open menu"}).click()
 await page.getByRole("link",{name:"Test run",exact:true}).click()
 await expect(page.getByRole("heading",{name:"10-minute shutdown test"})).toBeVisible()
 await expect(page.getByText(/Arm the master switch and a/)).toBeVisible()
 await expect(page.getByRole("button",{name:"Start live test"})).toHaveCount(0)
 expect(errors).toEqual([])
})

test("shared pages keep the selected menu and align test results with the title", async ({page})=>{
 const errors=watch(page)
 const go=async(name:string)=>{
   if(test.info().project.name==="phone")await page.getByRole("button",{name:"Open menu"}).click()
   await page.locator("nav").getByRole("link",{name,exact:true}).click()
   await expect(page.locator("h1")).toHaveText(name)
 }
 await page.route("**/api/v1/state",async route=>{
   const response=await route.fetch()
   const data=await response.json()
   data.jobs=[
     {id:"up",kind:"startup",state:"completed",steps:[{idx:0,name:"Web",action:"start",state:"done",attempts:1}],meta:{test_run:true,parent_job_id:"down"}},
     {id:"down",kind:"shutdown",state:"failed",meta:{test_run:true},steps:[{idx:0,name:"Archive",state:"blocked"},{idx:1,name:"Storage",state:"blocked",blocked_by:"waiting on Archive"}]}
   ]
   await route.fulfill({response,json:data})
 })
 await page.goto("/#simple")
 await expect(page.locator("h1")).toHaveText("Night routine")
 await go("Test run")
 await expect(page.getByRole("heading",{name:"Shutdown failed"})).toBeVisible()
 await expect(page.getByText("Could not stop Archive.",{exact:true})).toBeVisible()
 await expect(page.getByLabel("Test status")).toContainText("Early recovery completed")
 if(test.info().project.name==="desktop")await page.setViewportSize({width:1920,height:960})
 const title=await page.locator("h1").boundingBox()
 for(const card of await page.locator(".simpleWidth > section").all()){
   expect(Math.abs((await card.boundingBox())!.x-title!.x)).toBeLessThan(1)
 }
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
 await page.getByRole("link",{name:"View details"}).click()
 await expect(page.locator("h1")).toHaveText("Activity")
 await page.reload()
 await expect(page.locator("nav a")).toHaveCount(7)
 await expect(page.getByRole("button",{name:"Simple",exact:true})).toHaveAttribute("aria-pressed","true")
 await page.getByRole("button",{name:"Expert",exact:true}).click()
 await expect(page.locator("h1")).toHaveText("Overview")
 if(test.info().project.name==="phone")await page.getByRole("button",{name:"Open menu"}).click()
 await expect(page.locator("nav a[href='#ups']")).toHaveCount(0)
 await page.locator("nav").getByRole("button",{name:"Advanced",exact:true}).click()
 await expect(page.locator("nav a[href='#ups']")).toHaveCount(1)
 if(test.info().project.name==="phone")await page.getByRole("button",{name:"Close menu"}).click()
 for(const title of ["Night routine","Power outage","Cooler","Test run","Activity","Add host","Phone app"]){
   await go(title)
   await expect(page.locator("nav a[href='#systems']")).toHaveCount(1)
   await expect(page.getByRole("button",{name:"Expert",exact:true})).toHaveAttribute("aria-pressed","true")
 }
 expect(errors).toEqual([])
})

test("a host booting shows its deadline without a duplicate start button", async ({page})=>{
 await page.route("**/api/v1/state",async route=>{
   const response=await route.fetch()
   const data=await response.json()
   data.settings["automation.guest_boot_grace_sec"]=0
   data.jobs=[{id:"up",kind:"startup",priority:50,state:"running",meta:{test_run:true},steps:[
     {idx:0,name:"Archive",action:"start",state:"issued",method:"arduino_relay",attempts:1,deadline:"2026-01-01T02:15:00Z",evidence:{source:"probe",detail:"no route to host"}}
   ]}]
   await route.fulfill({response,json:data})
 })
 await page.goto("/#activity")
 await expect(page.getByText(/Checking until/)).toBeVisible()
 await expect(page.getByText(/no route to host/)).not.toBeVisible()
 await expect(page.getByRole("button",{name:"Start now"})).toHaveCount(0)
 await page.getByText("Connection details").click()
 await expect(page.getByText(/no route to host/)).toBeVisible()
})

test("an empty historical recovery is not presented as a successful restore", async ({page})=>{
 await page.route("**/api/v1/state",async route=>{
   const response=await route.fetch()
   const data=await response.json()
   data.jobs=[
     {id:"up",kind:"startup",state:"completed",meta:{test_run:true,parent_job_id:"down"}},
     {id:"down",kind:"shutdown",state:"failed",meta:{test_run:true},steps:[{idx:0,name:"Node",state:"blocked"}]}
   ]
   await route.fulfill({response,json:data})
 })
 await page.goto("/#test-run")
 await expect(page.getByLabel("Test status")).toContainText("No recovery commands were issued")
 await expect(page.getByLabel("Test status")).not.toContainText("Early recovery completed")
})

test("night routine shows current guest counts and the pending shutdown controls", async ({page})=>{
 await page.route("**/api/v1/state",async route=>{
   const response=await route.fetch()
   const data=await response.json()
   data.settings["automation.armed"]=true
   data.settings["scheduler.max_delay_min"]=240
   data.systems=[{id:"node",name:"Compute",start_timeout_sec:900},...["web","files","archive"].map((id,i)=>({id,name:id,parent_id:"node",vmid:i+1}))]
   data.observations={web:{state:"on",at:new Date()},files:{state:"off",at:new Date()},archive:{state:"on",at:"2000-01-01T00:00:00Z"}}
   data.schedules=[{id:"night",enabled:true,armed:true,name:"Night",days:[true],targets:{systems:["node"]},shutdown_at:"23:00",start_at:"06:00",start_enabled:true}]
   data.jobs=[{id:"due",kind:"shutdown",state:"pending",not_before:new Date(Date.now()+240000),meta:{schedule_id:"night",delayed_min:0}},
   {id:"previous",kind:"shutdown",state:"failed",meta:{schedule_id:"night",test_run:true},steps:[{state:"blocked",last_error:"active node task: vncshell"}]}]
   await route.fulfill({response,json:data})
 })
 await page.goto("/#simple")
 await expect(page.getByText(/An open Proxmox console/)).toBeVisible()
 await page.getByText("1 running · 1 stopped · 1 unconfirmed").click()
 await expect(page.getByText("2 · files")).toBeVisible()
 await expect(page.getByRole("button",{name:"Skip tonight"})).toBeVisible()
 await expect(page.getByRole("button",{name:"Delay 2 hours"})).toBeVisible()
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
})

test("changing routine times preserves host selection and stays in Simple",async({page})=>{
 const rule={id:"night",enabled:true,armed:true,name:"Night",days:[true,true,true,true,true,true,true],targets:{systems:["node"]},shutdown_at:"23:00",start_at:"06:00",start_enabled:true,warning_min:5}
 await page.route("**/api/v1/state",async route=>{
  const response=await route.fetch()
  const data=await response.json()
  data.schedules=[saved?.value || rule]
  data.jobs=[]
  await route.fulfill({response,json:data})
 })
 let saved:any
 await page.route("**/api/v1/save",async route=>{
   saved=route.request().postDataJSON()
   await route.fulfill({json:saved.value})
 })
 page.on("dialog",d=>d.accept("ARM"))
 await page.goto("/#simple")
 await page.getByRole("button",{name:"Edit times"}).click()
 await page.getByLabel("Shut down at").fill("22:00")
 await page.getByRole("button",{name:"Save times"}).click()
 await expect(page.getByText("22:00",{exact:true})).toBeVisible()
 expect(saved?.value).toEqual({...rule,shutdown_at:"22:00"})
 await expect(page.getByRole("button",{name:"Simple",exact:true})).toHaveAttribute("aria-pressed","true")
})

test("phone app screen offers tap-to-pair and notification routing",async({page})=>{
 let savedSettings:any
 await page.route("**/api/v1/state",async route=>{
  const response=await route.fetch()
  const data=await response.json()
  data.demo=false
  data.phones=[]
  if(savedSettings)Object.assign(data.settings,savedSettings)
  await route.fulfill({response,json:data})
 })
 await page.route("**/api/v1/phones",async route=>{
  const body=route.request().postDataJSON()
  if(body.action==="pair"){
   await route.fulfill({json:{
    code:"ABCD-EFGH",
    link:"rackpilot://pair?u=https%3A%2F%2Frackpilot.example.invalid%3A8787&c=ABCD-EFGH&p=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    url:"https://rackpilot.example.invalid:8787",
    pin:"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
    expires:new Date(Date.now()+600000).toISOString(),
    qr:"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
   }})
   return
  }
  await route.fulfill({json:{ok:true}})
 })
 await page.route("**/api/v1/settings",async route=>{
  savedSettings=route.request().postDataJSON().values
  await route.fulfill({json:{ok:true}})
 })
 await page.goto("/#phones")
 await expect(page.locator("h1")).toHaveText("Phone app")
 await page.getByRole("button",{name:"Pair a phone"}).click()
 const openApp=page.getByRole("link",{name:"Open in the RackPilot app"})
 await expect(openApp).toBeVisible()
 await expect(openApp).toHaveAttribute("href",/^rackpilot:\/\/pair\?/)
 await page.getByRole("button",{name:"Cancel pairing"}).click()
 await expect(openApp).toHaveCount(0)
 await expect(page.getByLabel("Before shutdown")).toHaveValue("app")
 await expect(page.getByLabel("Job progress and step details")).toHaveValue("off")
 await expect(page.getByLabel("Sign-ins and controller activity")).toHaveValue("off")
 await page.getByLabel("Before shutdown").selectOption("ntfy")
 await page.getByRole("button",{name:"Save notifications"}).click()
 await expect(page.getByRole("button",{name:"Save notifications"})).toBeDisabled()
 await expect(page.getByLabel("Before shutdown")).toHaveValue("ntfy")
 expect(savedSettings).toEqual({"notify.route_warning":"ntfy"})
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
})

test("power outage settings are accessible in Simple view and save cleanly",async({page})=>{
 let saved:any
 await page.route("**/api/v1/state",async route=>{
  const response=await route.fetch()
  const data=await response.json()
  if(saved?.value)data.domains=data.domains.map((d:any)=>d.id===saved.value.id?saved.value:d)
  await route.fulfill({response,json:data})
 })
 await page.route("**/api/v1/save",async route=>{
  saved=route.request().postDataJSON()
  await route.fulfill({json:saved.value})
 })
 await page.goto("/#outage")
 await expect(page.locator("h1")).toHaveText("Power outage")
 await page.getByRole("button",{name:"Simulate outage"}).click()
 await expect(page.getByLabel("Outage simulation")).toBeVisible()
 await page.getByLabel("Wait for steady power (min)").fill("8")
 await page.getByLabel("Wait for battery charge (%)").fill("65")
 await page.getByRole("button",{name:"Save outage settings"}).click()
 await expect(page.getByRole("button",{name:"Save outage settings"})).toBeDisabled()
 expect(saved?.kind).toBe("domain")
 expect(saved?.value?.policy?.recovery_stable_sec).toBe(480)
 expect(saved?.value?.policy?.min_recharge_pct).toBe(65)
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
})

test("cooler screen displays status, power, temperature and supports on/off/auto",async({page})=>{
 const errors=watch(page)
 await page.goto("/#climate")
 await expect(page.locator("h1")).toHaveText("Cooler")
 await expect(page.getByRole("heading",{name:"Coolzy"})).toBeVisible()
 await expect(page.getByText(/Automatic:/)).toBeVisible()
 await expect(page.getByText("30.8 °C",{exact:true})).toBeVisible()
 await page.getByRole("button",{name:"Turn on",exact:true}).click()
 await expect(page.getByText("212.4 W",{exact:true})).toBeVisible()
 await expect(page.getByText(/minimum run/i).first()).toBeVisible()
 await page.getByRole("button",{name:"Turn on for…"}).click()
 await page.getByRole("button",{name:/^2h · off/}).click()
 await expect(page.getByText(/Timed run; turns off at/)).toBeVisible()
 await page.getByRole("button",{name:"Rule settings"}).click()
 await page.getByLabel("Turn on above (°C)").fill("31.5")
 await page.getByRole("button",{name:"Save rule"}).click()
 await expect(page.getByText("On above 31.5 °C · Off at ≤ 30 °C")).toBeVisible()
 await page.getByRole("button",{name:"Turn off"}).click()
 await expect(page.getByText(/Off manually/i)).toBeVisible()
 await page.getByRole("button",{name:"Auto"}).click()
 await expect(page.getByText(/Off at 30\.8 °C/i)).toBeVisible()
 expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(page.viewportSize()!.width)
 expect(errors).toEqual([])
})
