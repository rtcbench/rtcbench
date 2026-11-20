import { test, expect } from "./fixtures";

test("large live results paginate, sort and shrink without rendering every stream", async ({
  page,
}) => {
  await page.clock.install();
  await page.clock.pauseAt(new Date());
  await page.routeWebSocket(/\/live$/, (ws) => ws.close());
  let viewers = Array.from({ length: 26_100 }, (_, index) => ({
    nickname: `viewer-${String(index).padStart(5, "0")}`,
    smooth_bitrate_bps: 500_000,
    smooth_fps: 15,
    dec_sm_fps: 15,
    dec_buf_fps: 15,
    est_dec_fps: 15,
    frame_jitter_us: 0,
    frames_complete: 300,
    frames_lost: 0,
    pli_sent: 0,
    max_recv_sid: 0,
    max_recv_tid: 0,
    sample_count: 10,
    last_seen_ago_ms: 0,
  }));
  await page.route(
    /\/api\/v1\/runs\/00000000-0000-4000-8000-000000000001(?:\/.*)?$/,
    async (route) => {
      const path = new URL(route.request().url()).pathname;
      if (path.endsWith("/series")) {
        await route.fulfill({
          json: {
            series: { start: 0, interval: 1, fields: ["t"], points: [] },
            viewers: {
              start: 0,
              interval: 1,
              history: [],
              fields: [
                "bitrate",
                "fps",
                "dec_fps",
                "buf_fps",
                "est_dec_fps",
                "jitter",
                "frames_complete",
                "frames_lost",
                "pli",
                "sid",
                "tid",
                "samples",
                "seen",
              ],
              names: viewers.map((v) => v.nickname),
              rows: viewers.map((v) => [
                v.smooth_bitrate_bps,
                v.smooth_fps,
                v.dec_sm_fps,
                v.dec_buf_fps,
                v.est_dec_fps,
                v.frame_jitter_us,
                v.frames_complete,
                v.frames_lost,
                v.pli_sent,
                v.max_recv_sid,
                v.max_recv_tid,
                v.sample_count,
                v.last_seen_ago_ms / 1000,
              ]),
            },
          },
        });
      } else if (path.endsWith("/files")) {
        await route.fulfill({ json: [] });
      } else if (path.endsWith("/config.yml")) {
        await route.fulfill({ body: "", contentType: "text/plain" });
      } else {
        await route.fulfill({
          json: {
            id: "00000000-0000-4000-8000-000000000001",
            name: "Full conference",
            status: "running",
            startedAt: new Date().toISOString(),
          },
        });
      }
    },
  );
  await page.goto("run/00000000-0000-4000-8000-000000000001");
  const table = page.getByRole("table", { name: "Viewers", exact: true });
  const section = page.locator("section").filter({ has: table });
  const pager = section.getByText(/^[0-9]+ to [0-9]+ of [0-9]+$/);
  await expect(pager).toContainText("1 to 100 of 26100");
  await expect(table.getByRole("row").nth(1)).toContainText("viewer-00000");
  expect(await table.getByRole("row").count()).toBeLessThanOrEqual(101);
  await section.getByRole("button", { name: "Next page", exact: true }).click();
  await expect(pager).toContainText("101 to 200 of 26100");
  await expect(table.getByRole("row").nth(1)).toContainText("viewer-00100");
  await table.getByRole("button", { name: "Viewer", exact: true }).click();
  await expect(pager).toContainText("1 to 100 of 26100");
  await expect(table.getByRole("row").nth(1)).toContainText("viewer-26099");
  await section.getByRole("button", { name: "Next page", exact: true }).click();
  viewers = viewers.slice(0, 4);
  await page.clock.runFor(2000);
  await expect(table.getByRole("row")).toHaveCount(5);
  await expect(pager).toHaveCount(0);
  await expect(table.getByRole("row").nth(1)).toContainText("viewer-00003");
});

test("slow polls finish before another request starts and stop when the tab closes", async ({
  page,
}) => {
  await page.clock.install();
  await page.clock.pauseAt(new Date());
  const pending: import("@playwright/test").Route[] = [];
  await page.routeWebSocket(/\/live$/, (ws) => ws.close());
  await page.route("**/api/v1/runs", (route) => {
    pending.push(route);
  });
  await page.goto("runs");
  await expect.poll(() => pending.length).toBe(1);
  await page.clock.runFor(6000);
  expect(pending).toHaveLength(1);
  await pending[0]!.fulfill({
    json: [
      {
        id: "00000000-0000-4000-8000-000000000001",
        name: "Slow response",
        status: "completed",
        startedAt: "2026-01-01T00:00:00Z",
        endedAt: "2026-01-01T00:01:00Z",
      },
    ],
  });
  await expect(
    page.getByRole("row", { name: "Slow response", exact: true }),
  ).toBeVisible();
  await page.clock.runFor(2000);
  await expect.poll(() => pending.length).toBe(2);
  await pending[1]!.fulfill({ json: [] });
  await expect(
    page.getByRole("row", { name: "Slow response", exact: true }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Close Runs", exact: true }).click();
  await page.clock.runFor(6000);
  expect(pending).toHaveLength(2);
});
