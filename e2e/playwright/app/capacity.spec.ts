import { test, expect } from "./fixtures";
import { mkdirSync, writeFileSync } from "node:fs";
import paper from "./paper.json" with { type: "json" };

test.use({ trace: "off" });
type CapacityConfig = {
  profile?: "paper";
  plugin: string;
  participants: number;
  rooms?: number;
  bitrateMbps?: number;
  deploymentAddress: string;
  mediaDirectory: string;
  loadGenerators: { url: string; clientIP: string }[];
};

test("conference sustains full-resolution delivery for 99% of participants", async ({
  browser,
}, info) => {
  test.skip(
    !process.env.RTCBENCH_CAPACITY,
    "Needs provisioned SFU, load generators and matching 1080p25 media",
  );
  const config: CapacityConfig = JSON.parse(process.env.RTCBENCH_CAPACITY!);
  const protocol = config.profile === "paper" ? paper : undefined;
  const warmup = protocol?.warmupSeconds ?? 0;
  const measured = protocol?.measurementSeconds ?? 180;
  const bitrate = protocol?.video.bitrateMbps ?? config.bitrateMbps ?? 3.5;
  test.setTimeout((warmup + measured + 180) * 1000);
  const plugin = config.plugin;
  const total = config.participants;
  const rooms = config.rooms ?? 1;
  const participantCount = total * rooms;
  if (protocol) {
    expect(total).toBe(protocol.participantsPerRoom);
    expect(protocol.conferenceCounts).toContain(rooms);
  }
  expect(total).toBeGreaterThan(1);
  expect(rooms === 1 || rooms >= config.loadGenerators.length).toBe(true);
  expect(config.loadGenerators.length).toBeGreaterThan(0);
  const stamp = Date.now();
  const room = `capacity-${stamp}`;
  const output = info.outputPath("conference");
  mkdirSync(output, { recursive: true });
  const errors: string[] = [];
  const clients: any[] = [];
  const samples: any[] = [];
  let stable = 0;
  let passed = false;
  let measuredSamples = 0;
  let allMeasuredHealthy = true;
  let previousFrames = 0,
    previousLost = 0;
  const history: {
    time: number;
    streams: Map<
      string,
      { frames: number; time: number; fullResolution: boolean }
    >;
  }[] = [];
  try {
    for (const [index, node] of config.loadGenerators.entries()) {
      const share = (count: number) =>
        Math.floor(count / config.loadGenerators.length) +
        (index < count % config.loadGenerators.length ? 1 : 0);
      const users = rooms === 1 ? share(total) : total;
      const localRooms = rooms === 1 ? 1 : share(rooms);
      const baseURL = node.url.replace(/\/?$/, "/");
      const context = await browser.newContext({
        baseURL,
        viewport: { width: 1440, height: 1000 },
        recordVideo: { dir: output, size: { width: 1440, height: 1000 } },
        extraHTTPHeaders: { Origin: new URL(baseURL).origin },
      });
      const page = await context.newPage();
      page.on("pageerror", (e) => errors.push(e.message));
      const request = context.request;
      const inventory = await (await request.get("api/v1/systems")).json();
      const deployment = inventory.deployments.find(
        (d: any) =>
          d.plugin === plugin && d.address === config.deploymentAddress,
      );
      if (!deployment) throw Error(`Missing ${plugin} large deployment`);
      const configName = `${plugin}-1080p25-${total}-${index}-${stamp}`;
      const name = `${plugin} 1080p25 ${bitrate}Mbps ${total} cameras x ${rooms} rooms/Load ${index + 1}`;
      const yaml = `apiVersion: rtcbench/v1
kind: VideoCallStressTest
metadata:
  name: ${configName}
spec:
  plugin: ${plugin}
${plugin === "janus" ? `  pluginConfig:\n    janus:\n      maxPublishers: ${total}\n` : ""}  conference:
    name: ${rooms === 1 ? room : `${room}-load${index}-room0`}
    usersPerRoom: ${users}
    totalRooms: ${localRooms}
    cameras:
      perRoom: ${users}
      mixedRole: true
      fileType: ivf
      videoCodec: vp9
      directory: ${JSON.stringify(config.mediaDirectory)}
      inMemory: true
      svc:
        mode: on
        spatialLayers: 1
        temporalLayers: 1
    joinPolicy:
      concurrency: ${rooms === 1 ? 2 : 8}
      alwaysRetryFailedJoins: false
      joinStartSpacing: ${rooms === 1 ? "500ms" : "100ms"}
  network:
    clientIP: ${node.clientIP}
  metrics:
    thresholds:
      - op: join
        maxFailureRate: 0
      - op: publish_video
        maxFailureRate: 0
  logging:
    directory: ./logs
    streams:
      - name: general
        level: info
      - name: signaling
        level: info
      - name: video_stats
        level: info
`;
      await page.goto("configs");
      await page
        .getByRole("button", { name: "New config", exact: true })
        .click();
      await page
        .getByRole("textbox", { name: "Name", exact: true })
        .fill(configName);
      await page.getByRole("textbox", { name: "YAML", exact: true }).fill(yaml);
      await page.getByRole("button", { name: "Save", exact: true }).click();
      await expect(
        page.getByRole("button", { name: "Edit", exact: true }),
      ).toBeVisible();
      await page.screenshot({ path: `${output}/config-${index}.png` });
      await page.getByRole("button", { name: "Run", exact: true }).click();
      await page.getByRole("textbox", { name: "Name", exact: true }).fill(name);
      for (const [label, value] of [
        ["Config", configName],
        ["Deployment", deployment.name],
      ]) {
        await page.getByRole("combobox", { name: label, exact: true }).click();
        await page.getByRole("option", { name: value, exact: true }).click();
      }
      await expect(
        page.getByRole("button", { name: "Start", exact: true }),
      ).toBeEnabled();
      const started = page.waitForResponse(
        (r) =>
          r.url().endsWith("/api/v1/runs") && r.request().method() === "POST",
      );
      await page.getByRole("button", { name: "Start", exact: true }).click();
      const response = await started;
      if (!response.ok()) throw Error(await response.text());
      const run = await response.json();
      clients.push({ context, request, page, id: run.id, users, name });
      writeFileSync(
        `${output}/runs.json`,
        JSON.stringify(
          clients.map((c) => ({ id: c.id, name: c.name, users: c.users })),
          null,
          2,
        ),
      );
      console.log("Started", run.id, name);
    }
    const begin = Date.now();
    const duration = protocol
      ? (warmup + measured) * 1000
      : Math.max(180_000, total * 400 + 120_000);
    while (Date.now() - begin < duration) {
      await new Promise((resolve) => setTimeout(resolve, 10_000));
      const reports = await Promise.all(
        clients.map(async (c) => {
          const report = await (
            await c.request.get(`api/v1/runs/${c.id}/viewers`, {
              timeout: 30_000,
            })
          ).json();
          for (const v of report.viewers) {
            expect(v.sample_time_us).toBeGreaterThan(0);
            v.sampleTime = v.sample_time_us / 1000;
          }
          return report;
        }),
      );
      for (const c of clients) {
        const run = await (await c.request.get(`api/v1/runs/${c.id}`)).json();
        if (run.status !== "running")
          throw Error(`${c.id}: ${run.status}: ${run.error ?? "run ended"}`);
      }
      const viewers = reports.flatMap((r) => r.viewers);
      const active = viewers.filter((v) => v.last_seen_ago_ms < 15_000);
      const receivers = new Map<string, number>();
      for (const v of active) {
        const key = v.nickname.slice(0, v.nickname.lastIndexOf("["));
        receivers.set(key, (receivers.get(key) ?? 0) + 1);
      }
      const frames = viewers.reduce((n, v) => n + v.frames_complete, 0);
      const lost = viewers.reduce((n, v) => n + v.frames_lost, 0);
      const loss =
        (lost - previousLost) /
        Math.max(1, frames - previousFrames + lost - previousLost);
      previousFrames = frames;
      previousLost = lost;
      const fps = active.map((v) => v.smooth_fps).sort((a, b) => a - b);
      const fullReceivers = [...receivers.values()].filter(
        (n) => n === total - 1,
      ).length;
      const now = Date.now();
      history.push({
        time: now,
        streams: new Map(
          viewers.map((v) => [
            v.nickname,
            {
              frames: v.frames_complete,
              time: v.sampleTime,
              fullResolution: v.frame_width === 1920 && v.frame_height === 1080,
            },
          ]),
        ),
      });
      const baseline = history.findLast((h) => now - h.time >= 60_000);
      const perReceiver = new Map<string, number[]>();
      if (baseline)
        for (const v of active) {
          const key = v.nickname.slice(0, v.nickname.lastIndexOf("["));
          const rates = perReceiver.get(key) ?? [];
          const prior = baseline.streams.get(v.nickname);
          rates.push(
            prior &&
              v.sampleTime > prior.time &&
              history
                .filter((h) => h.time >= baseline.time)
                .every((h) => h.streams.get(v.nickname)?.fullResolution)
              ? (v.frames_complete - prior.frames) /
                  ((v.sampleTime - prior.time) / 1000)
              : 0,
          );
          perReceiver.set(key, rates);
        }
      const healthyParticipants = [...perReceiver.values()].filter(
        (rates) =>
          rates.length === total - 1 && rates.every((fps) => fps >= 24.75),
      ).length;
      const healthy = healthyParticipants >= Math.ceil(participantCount * 0.99);
      stable = healthy ? stable + 1 : 0;
      const rates = [...perReceiver.values()].flat().sort((a, b) => a - b);
      const row = {
        seconds: Math.round((Date.now() - begin) / 1000),
        active: active.length,
        expected: participantCount * (total - 1),
        receivers: receivers.size,
        fullReceivers,
        healthyParticipants,
        requiredHealthy: Math.ceil(participantCount * 0.99),
        medianFPS: fps[Math.floor(fps.length / 2)] ?? 0,
        p05FPS: fps[Math.floor(fps.length * 0.05)] ?? 0,
        minCompleteFPS: rates[0] ?? 0,
        p01CompleteFPS: rates[Math.floor(rates.length * 0.01)] ?? 0,
        medianCompleteFPS: rates[Math.floor(rates.length / 2)] ?? 0,
        lossPercent: loss * 100,
        aggregateMbps: reports.reduce(
          (n, r) => n + r.aggregate_bitrate_mbps,
          0,
        ),
        stableSeconds: stable * 10,
      };
      if (protocol && row.seconds >= warmup + 60) {
        measuredSamples++;
        allMeasuredHealthy &&= healthy;
      }
      samples.push(row);
      writeFileSync(`${output}/metrics.json`, JSON.stringify(samples, null, 2));
      writeFileSync(
        `${output}/streams-${row.seconds}.json`,
        JSON.stringify(reports),
      );
      console.log(JSON.stringify(row));
      if (row.active > row.expected)
        throw Error(
          `Room isolation failed: ${row.active} streams exceed ${row.expected}`,
        );
      if (!protocol && stable >= 3) {
        passed = true;
        break;
      }
      if (
        !protocol &&
        row.seconds >= 100 &&
        samples
          .slice(-3)
          .every(
            (s) =>
              s.medianCompleteFPS > 0 &&
              s.healthyParticipants < Math.ceil(participantCount * 0.99),
          )
      )
        break;
    }
    if (protocol) passed = measuredSamples > 0 && allMeasuredHealthy;
    for (const [i, c] of clients.entries())
      await c.page.screenshot({ path: `${output}/live-${i}.png` });
  } catch (error) {
    errors.push(String(error));
    throw error;
  } finally {
    await Promise.all(
      clients.map(async (c, i) => {
        try {
          const run = await (await c.request.get(`api/v1/runs/${c.id}`)).json();
          if (run.status === "running") {
            await c.page
              .getByRole("button", { name: "Stop", exact: true })
              .click({ timeout: 15_000 });
            await c.page
              .getByRole("alertdialog")
              .getByRole("button", { name: "Stop", exact: true })
              .click();
          }
        } catch (e) {
          errors.push(`Could not stop ${c.id} through the GUI: ${e}`);
        }
        try {
          await expect(
            c.page.getByRole("button", { name: "Run again", exact: true }),
          ).toBeVisible({ timeout: 120_000 });
          await c.page.screenshot({ path: `${output}/result-${i}.png` });
        } catch (e) {
          errors.push(String(e));
        }
        const result = await (
          await c.request.get(`api/v1/runs/${c.id}`)
        ).json();
        writeFileSync(
          `${output}/result-${i}.json`,
          JSON.stringify(result, null, 2),
        );
        await c.context.close();
      }),
    );
    writeFileSync(
      `${output}/assessment.json`,
      JSON.stringify(
        {
          revision: process.env.RTCBENCH_TEST_REVISION,
          protocol,
          loadGenerators: config.loadGenerators,
          measuredSamples,
          measurementClock: "receiver sample_time_us",
          realPullRequests: [26, 20],
          plugin,
          total,
          rooms,
          participantCount,
          room,
          passed,
          errors,
          source: `1920x1080 VP9 single paced layer, 25fps, ${bitrate}Mbps target per stream`,
          timing: protocol
            ? `${warmup}s warm-up, ${measured}s measured; every measured poll must pass`
            : "Three successive healthy polls after a 60s quality window",
          criteria:
            "At least 99% of participants receive all N-1 streams at >=24.75 complete frames/sec over a rolling 60sec window. Every sampled stream must report 1920x1080 throughout that window. Frames use PR #20 complete reference-continuous picture accounting; this is an RTP-derived estimate, not a browser decoder measurement.",
          samples,
        },
        null,
        2,
      ),
    );
    console.log("Assessment", passed ? "PASS" : "FAIL", output);
  }

  expect(errors).toEqual([]);
  expect(passed, `See ${output}/assessment.json for measured delivery`).toBe(
    true,
  );
});
