import { chromium } from "playwright";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { CDPSession } from "playwright";

const base = process.env.RTCBENCH_URL ?? "http://127.0.0.1:18726/";
const config = process.env.DEMO_CONFIG ?? "livekit-demo";
const name = process.env.DEMO_RUN ?? config;
const dir = process.env.DEMO_DIR ?? "demo-video";
const seconds = Number(process.env.DEMO_SECONDS ?? 15);
const scale = Number(process.env.DEMO_SCALE ?? 1.5);
const quality = Number(process.env.DEMO_QUALITY ?? 95);
const at = (key: string, fallback: number) =>
  Math.min(seconds, Number(process.env[key] ?? fallback)) * 1000;
const size = {
  width: Number(process.env.DEMO_WIDTH ?? 2560),
  height: Number(process.env.DEMO_HEIGHT ?? 1440),
};

await mkdir(dir, { recursive: true });
const browser = await chromium.launch();
const context = await browser.newContext({ viewport: size });
const page = await context.newPage();
const frames = join(dir, "frames");
await mkdir(frames, { recursive: true });
const timeline: { file: string; at: number }[] = [];
const writes: Promise<void>[] = [];
const screencast: CDPSession = await context.newCDPSession(page);
screencast.on("Page.screencastFrame", ({ data, metadata, sessionId }) => {
  const file = join(frames, `${String(timeline.length).padStart(6, "0")}.jpg`);
  timeline.push({ file, at: metadata.timestamp ?? Date.now() / 1000 });
  writes.push(writeFile(file, Buffer.from(data, "base64")));
  void screencast.send("Page.screencastFrameAck", { sessionId });
});
await screencast.send("Page.startScreencast", {
  format: "jpeg",
  quality,
  maxWidth: size.width,
  maxHeight: size.height,
  everyNthFrame: 1,
});
const started = Date.now();
const marks: Record<string, unknown> = {};
const mark = (key: string, value: unknown = (Date.now() - started) / 1000) =>
  (marks[key] = value);
const until = (ms: number) =>
  page.waitForTimeout(Math.max(0, started + ms - Date.now()));
const scrollTo = (heading: RegExp) =>
  page
    .getByRole("heading", { name: heading })
    .evaluate((node) =>
      node.scrollIntoView({ behavior: "smooth", block: "start" }),
    );

await page.goto(base + "runs");
await page.addStyleTag({ content: `html { zoom: ${scale}; }` });
const newRun = page.getByRole("button", { name: "New run", exact: true });
await newRun.waitFor();
await until(700);
await newRun.click();
await page
  .getByRole("textbox", { name: "Name", exact: true })
  .pressSequentially(name, { delay: 40 });
await page.getByRole("combobox", { name: "Config", exact: true }).click();
await until(2800);
await page.getByRole("option", { name: config, exact: true }).click();
await until(3600);
await page.getByRole("button", { name: "Start", exact: true }).click();
mark("start");
await page.getByRole("heading", { name, exact: true }).waitFor();
const id = page.url().match(/run\/([^/?#]+)/)?.[1];

const plot = page
  .locator('[data-slot="timeline-chart"] [role="slider"]')
  .first();
await plot.waitFor();
await until(at("DEMO_FOCUS", 20));
mark("focus");
await scrollTo(/^Timeline/);

if (Number(process.env.DEMO_VIEWERS ?? 34) < seconds) {
  await until(at("DEMO_VIEWERS", 34));
  mark("viewers");
  await scrollTo(/^Viewers/);
  await page.waitForTimeout(800);
  const table = page
    .getByRole("table", { name: "Viewers" })
    .locator("xpath=ancestor::*[@data-slot='table-container']");
  mark("viewersScroll");
  await table.evaluate(
    (node, { px, ms }) =>
      new Promise<void>((resolve) => {
        const from = node.scrollTop;
        const t0 = performance.now();
        const step = (now: number) => {
          const k = Math.min(1, (now - t0) / ms);
          node.scrollTop = from + px * k;
          if (k < 1) requestAnimationFrame(step);
          else resolve();
        };
        requestAnimationFrame(step);
      }),
    {
      px: Number(process.env.DEMO_VIEWERS_PX ?? 3600),
      ms: Number(process.env.DEMO_VIEWERS_MS ?? 11000),
    },
  );
  mark("viewersEnd");
  await until(at("DEMO_BACK", 47));
  mark("back");
  await scrollTo(/^Timeline/);
}

await until(at("DEMO_SWEEP", 62));
mark("sweep");
const box = await plot.boundingBox();
if (box) {
  const steps = 160;
  for (let i = 0; i <= steps; i++) {
    await page.mouse.move(
      box.x + (box.width * i) / steps,
      box.y + box.height / 2,
    );
    await page.waitForTimeout(40);
  }
}
mark("sweepEnd");
if (Number(process.env.DEMO_RUNS ?? 41) < seconds) {
  await until(at("DEMO_RUNS", 41));
  mark("runs");
  await page.getByRole("tab", { name: "Runs" }).click();
  const row = page.getByRole("row").filter({ hasText: name });
  const sparks = row.locator("svg");
  await sparks.first().waitFor();
  mark("sparklines", [
    await sparks.first().boundingBox(),
    await sparks.last().boundingBox(),
  ]);
}
await until(seconds * 1000);
mark("end");

await screencast.send("Page.stopScreencast");
await Promise.all(writes);
await context.close();
await browser.close();
if (id) await fetch(`${base}api/v1/runs/${id}/stop`, { method: "POST" });
await writeFile(
  join(dir, "frames.json"),
  JSON.stringify({ size, marks, frames: timeline }),
);
console.log(`${timeline.length} frames in ${frames}`);
