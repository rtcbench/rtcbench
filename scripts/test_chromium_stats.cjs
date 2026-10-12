const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "../docker/bench/chromium-stats.js"), "utf8");

function harness(search = "?stats-id=test-page") {
    const records = [];
    const warnings = [];
    let timer;
    class Peer {
        constructor() { this.connectionState = "connected"; this.report = new Map(); }
        async getStats() { return this.report; }
    }
    const context = vm.createContext({
        URLSearchParams, crypto: {getRandomValues: bytes => bytes.fill(42)},
        location: {search}, RTCPeerConnection: Peer,
        console: {log: value => records.push(JSON.parse(value)), warn: (...values) => warnings.push(values)},
        setInterval: (callback, ms) => { assert.equal(ms, 1000); timer = callback; return 1; },
        clearInterval: id => assert.equal(id, 1),
    });
    context.window = context;
    vm.runInContext(source, context);
    return {context, records, warnings, Peer, timer: () => timer()};
}

test("one JSONL record per inbound video stream with missing fields explicit", async () => {
    const h = harness();
    const peer = new h.context.RTCPeerConnection();
    assert.ok(peer instanceof h.Peer);
    peer.report = new Map([
        ["a", {id: "a", type: "inbound-rtp", kind: "video", timestamp: 1700000000000, ssrc: 5, bytesReceived: 123}],
        ["b", {id: "b", type: "inbound-rtp", mediaType: "video", timestamp: 1700000000000, ssrc: 6, jitter: 0}],
        ["audio", {type: "inbound-rtp", kind: "audio"}],
        ["sent", {type: "outbound-rtp", kind: "video"}],
    ]);
    await h.timer();
    assert.equal(h.records.length, 2);
    assert.equal(h.records[0].pageId, "test-page");
    assert.equal(h.records[0].bytesReceived, 123);
    assert.equal(h.records[0].frameHeight, null);
    assert.equal(h.records[1].jitter, 0);
    assert.equal(h.records[1].peerConnectionId, h.records[0].peerConnectionId);
    for (const name of ["timestamp", "ssrc", "bytesReceived", "packetsReceived", "jitter", "framesDecoded",
        "frameWidth", "frameHeight", "totalInterFrameDelay", "totalSquaredInterFrameDelay", "jitterBufferDelay", "jitterBufferEmittedCount"]) {
        assert.ok(Object.hasOwn(h.records[0], name), name);
    }
});

test("overlapping polls do not duplicate records and failed peers do not block healthy peers", async () => {
    const h = harness();
    const slow = new h.context.RTCPeerConnection();
    let release;
    slow.getStats = () => new Promise(resolve => { release = resolve; });
    const failed = new h.context.RTCPeerConnection();
    failed.getStats = async () => { throw new Error("closed during poll"); };
    const first = h.timer();
    await h.timer();
    release(new Map([["a", {id: "a", type: "inbound-rtp", kind: "video"}]]));
    await first;
    assert.equal(h.records.length, 1);
    assert.equal(h.warnings.length, 1);
    slow.connectionState = "closed";
    failed.connectionState = "closed";
    await h.timer();
    assert.equal(h.records.length, 1);
    h.context.RTCBenchStats.stop();
});

test("loading the collector twice preserves its constructor and poller", () => {
    const h = harness();
    const constructor = h.context.RTCPeerConnection;
    const collector = h.context.RTCBenchStats;
    vm.runInContext(source, h.context);
    assert.equal(h.context.RTCPeerConnection, constructor);
    assert.equal(h.context.RTCBenchStats, collector);
});

test("page IDs do not require secure-context randomUUID", async () => {
    const h = harness("");
    const peer = new h.context.RTCPeerConnection();
    peer.report.set("video", {id: "video", type: "inbound-rtp", kind: "video"});
    await h.timer();
    assert.equal(h.records[0].pageId, "2a".repeat(16));
});
