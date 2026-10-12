(() => {
    if (window.RTCBenchStats || !window.RTCPeerConnection) return;
    const peers = new Map();
    const pageId = new URLSearchParams(window.location.search).get("stats-id") ||
        Array.from(crypto.getRandomValues(new Uint8Array(16)), value => value.toString(16).padStart(2, "0")).join("");
    const fields = ["timestamp", "ssrc", "bytesReceived", "packetsReceived", "jitter",
        "framesDecoded", "framesRendered", "frameWidth", "frameHeight", "totalInterFrameDelay",
        "totalSquaredInterFrameDelay", "jitterBufferDelay", "jitterBufferEmittedCount"];
    let nextPeer = 0;
    let polling = false;
    window.RTCPeerConnection = new Proxy(window.RTCPeerConnection, {
        construct(target, args, newTarget) {
            const peer = Reflect.construct(target, args, newTarget);
            peers.set(peer, ++nextPeer);
            return peer;
        },
    });
    async function sample() {
        if (polling) return;
        polling = true;
        try {
            await Promise.all(Array.from(peers, async ([peer, peerConnectionId]) => {
                if (peer.connectionState === "closed") {
                    peers.delete(peer);
                    return;
                }
                try {
                    const report = await peer.getStats();
                    for (const stat of report.values()) {
                        if (stat.type !== "inbound-rtp" || (stat.kind || stat.mediaType) !== "video") continue;
                        const record = {source: "chromium", pageId, peerConnectionId, id: stat.id,
                            trackIdentifier: stat.trackIdentifier ?? null};
                        for (const field of fields) record[field] = stat[field] ?? null;
                        console.log(JSON.stringify(record));
                    }
                } catch (error) {
                    console.warn("Chromium stats collection failed:", String(error));
                }
            }));
        } finally {
            polling = false;
        }
    }
    const timer = setInterval(sample, 1000);
    window.RTCBenchStats = {sample, stop: () => clearInterval(timer)};
})();
