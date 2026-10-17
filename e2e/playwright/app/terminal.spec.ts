import { test, expect, tabAction } from "./fixtures";

test("disabled terminals retry once then explain the required setting", async ({
  page,
}) => {
  test.skip(
    !!process.env.RTCBENCH_BASE_URL,
    "Uses the isolated server's default settings",
  );
  let attempts = 0;
  page.on("response", (response) => {
    if (new URL(response.url()).pathname.endsWith("/api/v1/terminal"))
      attempts++;
  });
  await page.goto("terminal");
  await expect(page.getByRole("alert")).toContainText("terminal.server");
  expect(attempts).toBe(2);
  await expect(
    page.getByRole("alert").getByRole("button", { name: "Reconnect terminal" }),
  ).toBeVisible();
});

test("first terminal opens below and the split survives a reload", async ({
  page,
}) => {
  await page.goto("welcome");
  await page
    .locator("[data-pane-header]")
    .getByRole("button", { name: "Open a tab", exact: true })
    .click();
  await page
    .getByRole("menuitem", { name: "New Terminal", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Open terminal", exact: true })
    .click();
  await expect(page.getByRole("tabpanel")).toHaveCount(2);
  await expect
    .poll(async () => {
      const [first, second] = await Promise.all([
        page.getByRole("tabpanel").first().boundingBox(),
        page.getByRole("tabpanel").last().boundingBox(),
      ]);
      return second!.y - first!.y - first!.height;
    })
    .toBeGreaterThan(0);
  await page.reload();
  await expect(page.getByRole("tabpanel")).toHaveCount(2);
});

test("terminal reconnect button and refresh menu retry through the terminal handle", async ({
  page,
}) => {
  let attempts = 0;
  await page.route(/\/api\/v1\/terminal(?:\?.*)?$/, (route) => {
    attempts++;
    return route.fulfill({
      status: 403,
      json: { error: "terminal.server is disabled" },
    });
  });
  await page.goto("terminal");
  const tab = page.getByRole("tab", { name: "Terminal", exact: true });
  const reconnect = page.getByRole("button", {
    name: "Reconnect Terminal",
    exact: true,
  });
  await expect(reconnect).toBeVisible();
  const close = page.getByRole("button", {
    name: "Close Terminal",
    exact: true,
  });
  const [left, right] = await Promise.all([
    reconnect.boundingBox(),
    close.boundingBox(),
  ]);
  await expect(
    page
      .locator("[data-pane-header]")
      .filter({ has: tab })
      .getByRole("button", {
        name: "Reconnect Terminal",
        exact: true,
      }),
  ).toBeVisible();
  expect(
    Math.abs(left!.y + left!.height / 2 - right!.y - right!.height / 2),
  ).toBeLessThan(1);
  await expect(page.getByRole("alert")).toContainText("terminal.server");
  await expect.poll(() => attempts).toBe(2);
  await reconnect.click();
  await expect.poll(() => attempts).toBe(4);
  await tabAction(tab, "Refresh tab");
  await expect.poll(() => attempts).toBe(6);
  await expect(page.getByRole("alert")).toContainText("terminal.server");
});

for (const kind of ["server", "instances", "deployments"] as const) {
  test(`${kind} terminal executes input over the authenticated WebSocket`, async ({
    page,
    request,
  }) => {
    test.skip(
      !process.env.RTCBENCH_TERMINAL_TESTS,
      "Needs an enabled Linux test controller and managed deployment",
    );
    const inventory = await (await request.get("api/v1/systems")).json();
    const deployment = inventory.deployments.find(
      (d: { hostId?: string; status: string }) =>
        d.hostId && d.status === "ready",
    );
    if (kind !== "server")
      expect(deployment, "A ready managed deployment is required").toBeTruthy();
    const target =
      kind === "server"
        ? "terminal"
        : `terminal/${kind}/${kind === "instances" ? deployment.hostId : deployment.id}`;
    let output = "";
    let connections = 0;
    page.on("websocket", (socket) => {
      connections++;
      socket.on("framereceived", ({ payload }) => {
        output += payload.toString();
      });
    });
    await page.goto(target);
    await expect(
      page.getByRole("status").filter({ hasText: /^Connected$/ }),
    ).toHaveCount(1);
    await page
      .getByRole("group", { name: "Terminal input", exact: true })
      .click();
    await expect(
      page.getByRole("textbox", { name: "Terminal input", exact: true }),
    ).toBeFocused();
    await page.keyboard.type("printf 'RTC%s\\n' 'BENCH_E2E'");
    await page.keyboard.press("Enter");
    await expect.poll(() => output).toContain("RTCBENCH_E2E");
    await expect(page.getByRole("alert")).toHaveCount(0);
    await expect(page.getByRole("button", { name: /^Reconnect / })).toHaveCount(
      0,
    );
    const before = connections;
    await tabAction(
      page.getByRole("tab", { selected: true }).last(),
      "Refresh tab",
    );
    await expect.poll(() => connections).toBe(before + 1);
    await expect(
      page.getByRole("status").filter({ hasText: /^Connected$/ }),
    ).toHaveCount(1);
    await expect(page.getByRole("alert")).toHaveCount(0);
  });
}

test("the terminal tab menu picks a theme and the terminal goes full screen", async ({
  page,
}) => {
  await page.goto("terminal");

  const screen = page.locator(".wterm");
  const tab = page.getByRole("tab", { name: "Terminal", exact: true });
  const themeMenu = async () => {
    await tab.click({ button: "right" });
    await page.getByRole("menuitem", { name: "Theme", exact: true }).hover();
    return page.getByRole("menuitemcheckbox", {
      name: "Solarized",
      exact: true,
    });
  };
  await (await themeMenu()).click();
  await expect(page.getByRole("menu")).toHaveCount(0);
  await expect(screen).toHaveCSS("background-color", "rgb(0, 43, 54)");
  await page.reload();
  await expect(screen).toHaveCSS("background-color", "rgb(0, 43, 54)");
  await expect(await themeMenu()).toHaveAttribute("aria-checked", "true");
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(page.locator('[role="menu"]')).toHaveCount(0);
  await page
    .getByRole("tab", { name: "Welcome", exact: true })
    .click({ button: "right" });
  await expect(page.getByRole("menu")).toBeVisible();
  await expect(
    page.getByRole("menuitem", { name: "Theme", exact: true }),
  ).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(page.locator('[role="menu"]')).toHaveCount(0);
  await expect(
    page.getByRole("tab", { name: "Welcome", exact: true }),
  ).toBeFocused();
  await tab.click();
  await expect(tab).toHaveAttribute("aria-selected", "true");

  const full = page.getByRole("button", { name: "Full screen", exact: true });
  const frame = page.locator('[data-slot="terminal"]');
  await full.click();
  await expect(full).toHaveAttribute("aria-pressed", "true");
  await expect
    .poll(() => frame.evaluate((el) => el.matches(":popover-open")))
    .toBe(true);
  const viewport = page.viewportSize()!;
  expect(await frame.boundingBox()).toEqual({
    x: 0,
    y: 0,
    width: viewport.width,
    height: viewport.height,
  });
  await full.click();
  await expect(full).toHaveAttribute("aria-pressed", "false");
  expect(await frame.evaluate((el) => el.matches(":popover-open"))).toBe(false);
});
