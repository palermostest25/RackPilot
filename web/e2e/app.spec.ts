import { expect, test, type Page } from "@playwright/test";

const pages: [string, string][] = [
  ["overview", "Overview"],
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
  await page.getByLabel("Powered by").selectOption("")
  await page.getByRole("button",{name:/Save host and get installer/}).click()
  await expect(page.getByText(/Elevated 64-bit PowerShell/)).toBeVisible()
  await expect(page.getByRole("button",{name:/Generate installer/})).toBeDisabled()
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
