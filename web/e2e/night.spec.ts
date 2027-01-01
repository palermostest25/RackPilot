import { expect, test, type Page } from "@playwright/test";

async function routine(page: Page, jobs: any[] = [], checks: any = {}) {
  await page.route("**/api/v1/state", async (route) => {
    const response = await route.fetch();
    const data = await response.json();
    data.settings["automation.armed"] = true;
    data.settings["scheduler.max_delay_min"] = 360;
    data.schedules = ["First", "Second"].map((name) => ({
      ...data.schedules[0],
      id: name,
      name,
      enabled: true,
      armed: true,
      start_enabled: true,
      targets: { systems: ["node"] },
    }));
    data.systems = [
      {
        id: "node",
        name: "Node",
        kind: "proxmox_node",
        start_timeout_sec: 600,
      },
      {
        id: "guest",
        name: "Guest",
        kind: "guest",
        parent_id: "node",
        vmid: 11,
      },
    ];
    data.observations = {
      node: { state: "on", at: "2001-01-01T00:00:00Z" },
      guest: { state: "off", trusted: false, at: new Date() },
    };
    data.jobs = jobs;
    data.checks = checks;
    await route.fulfill({ response, json: data });
  });
}

test("live test keeps the selected night schedule and refuses a missing one", async ({
  page,
}) => {
  await routine(page);
  await page.goto("/#simple");
  await page.getByLabel("Night schedule").selectOption("Second");
  await page.getByRole("link", { name: "10-minute test" }).click();
  await expect(page.getByRole("combobox", { name: "Schedule" })).toHaveValue(
    "Second",
  );
  await page.goto("/#simple");
  await expect(page.getByLabel("Night schedule")).toBeVisible();
  await page.goto("/#test-run?schedule=deleted");
  await expect(page.getByText(/unavailable for testing/)).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Check before test" }),
  ).toHaveCount(0);
});

test("the home page shows what would hold up the next shutdown", async ({
  page,
}) => {
  const ready = {
    checked_at: new Date(),
    systems: ["Guest", "Node"],
    excluded: [],
    changes: ["added Fresh (CT 12)"],
    blockers: [],
  };
  await routine(page, [], {
    First: {
      ...ready,
      blockers: [
        {
          name: "Guest",
          vmid: 11,
          reason: "is locked by Proxmox (backup)",
          action: "let the backup finish",
          hosts: ["Node"],
        },
      ],
    },
    Second: ready,
  });
  await page.goto("/#simple");
  const card = page.getByLabel("Next shutdown check");
  await expect(card).toContainText("1 problem before the next shutdown");
  await expect(card).toContainText("Guest (ID 11) is locked by Proxmox");
  await expect(card).toContainText("Would stay on: Node.");
  await expect(card).toContainText("To fix: let the backup finish.");
  await page.getByLabel("Night schedule").selectOption("Second");
  await expect(card).toContainText("Ready for the next shutdown");
  await expect(card).toContainText("2 systems turn off");
  await expect(card).toContainText("added Fresh (CT 12)");
  const sent = page.waitForRequest("**/api/v1/check");
  await card.getByRole("button", { name: "Check now" }).click();
  expect((await sent).postDataJSON()).toMatchObject({ schedule: "Second" });
});

test("night, overview and inventory agree on stale or untrusted observations", async ({
  page,
}) => {
  await routine(page);
  await page.goto("/#simple");
  await expect(
    page.getByText("0 running · 0 stopped · 1 unconfirmed"),
  ).toBeVisible();
  await page.goto("/#overview");
  await expect(page.getByText("0 / 2", { exact: true })).toBeVisible();
  await page.goto("/#systems");
  await expect(
    page.locator("tbody .badge", { hasText: "unknown" }),
  ).toHaveCount(2);
});

test("pending controls respect the paired wake and exclude test shutdowns", async ({
  page,
}) => {
  const due = Date.now() + 300000;
  const pending = {
    id: "scheduled",
    plan: { kind: "shutdown", estimated_sec: 30, steps: [] },
    priority: 50,
    kind: "shutdown",
    state: "pending",
    not_before: new Date(due),
    meta: {
      schedule_id: "First",
      delayed_min: 0,
      wake_at: new Date(due + 120 * 60000),
    },
  };
  await routine(page, [
    pending,
    {
      ...pending,
      id: "test",
      meta: { schedule_id: "Second", test_run: true, delayed_min: 0 },
    },
  ]);
  await page.goto("/#simple");
  await expect(
    page.getByRole("button", { name: "Skip tonight" }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Delay 2 hours" })).toHaveCount(
    0,
  );
  await page.goto("/#activity");
  const delay = page.getByLabel("Delay (min)");
  await delay.fill("120");
  await expect(
    page.getByRole("button", { name: "Delay shutdown" }),
  ).toBeDisabled();
  await delay.fill("119");
  await expect(
    page.getByRole("button", { name: "Delay shutdown" }),
  ).toBeEnabled();
  await page.goto("/#notifications");
  await expect(page.getByRole("button", { name: "Skip tonight" })).toHaveCount(
    1,
  );
  await expect(page.getByRole("button", { name: "Delay 2 hours" })).toHaveCount(
    0,
  );
});
