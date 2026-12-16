/* p2p_probe_tests.js — a LAN or VPN path must never be reported as direct. */
import { addressKind, keepPublicCandidates, summarizeStats, verdict } from '../js/p2p_probe.js';

let passed = 0;
let failed = 0;

function assert(cond, msg) {
  if (cond) { passed++; console.log("  ✓ " + msg); }
  else { failed++; console.error("  ✗ FAIL: " + msg); }
}

console.log("\n=== address classification ===");
for (const a of ["10.1.1.1", "192.168.1.1", "172.16.0.1", "172.31.9.9", "100.64.0.1", "100.127.1.1", "127.0.0.1",
  "169.254.1.1", "0.0.0.0", "fd7a:115c:a1e0::1", "fe80::1", "::1", "::ffff:10.0.0.1", "abc.local", "1.2.3.999", "", undefined]) {
  assert(addressKind(a) === "private", `${a} is not public`);
}
for (const a of ["203.0.113.9", "172.32.0.1", "100.128.0.1", "100.63.0.1"]) assert(addressKind(a) === "ipv4", `${a} is public IPv4`);
assert(addressKind("2001:db8::1") === "ipv6", "global unicast is public IPv6");

console.log("\n=== SDP filtering ===");
const sdp = ["v=0", "m=video 9 UDP/TLS/RTP/SAVPF 96",
  "a=candidate:1 1 udp 2130706431 10.1.1.1 8555 typ host",
  "a=candidate:2 1 udp 2130706431 2001:db8::1 8555 typ host",
  "a=candidate:3 1 udp 1694498815 203.0.113.9 9024 typ srflx raddr 0.0.0.0 rport 9024",
  "a=end-of-candidates", ""].join("\r\n");
const out = keepPublicCandidates(sdp);
assert(!out.sdp.includes("10.1.1.1"), "the private candidate is removed");
assert(out.sdp.includes("2001:db8::1") && out.sdp.includes("203.0.113.9"), "public candidates survive");
assert(out.kept.ipv4 === 1 && out.kept.ipv6 === 1, "kept candidates are counted per family");
assert(out.sdp.startsWith("v=0\r\nm=video") && out.sdp.endsWith("a=end-of-candidates\r\n"), "other lines are untouched");

console.log("\n=== verdict ===");
const stats = (address, framesDecoded) => [
  { id: "T", type: "transport", selectedCandidatePairId: "P" },
  { id: "P", type: "candidate-pair", remoteCandidateId: "R", currentRoundTripTime: 0.0434 },
  { id: "R", type: "remote-candidate", address, protocol: "udp" },
  { id: "V", type: "inbound-rtp", kind: "video", framesDecoded, frameWidth: 1920, frameHeight: 1080 },
];
const direct = summarizeStats(stats("2001:db8::1", 300));
assert(verdict(direct) === "direct" && direct.path === "ipv6", "public pair with frames is direct");
assert(direct.rttMs === 43 && direct.size === "1920x1080", "RTT and size are reported");
assert(verdict(summarizeStats(stats("203.0.113.9", 0))) === "no-video", "connected without frames is not a success");
assert(verdict(summarizeStats(stats("10.1.1.1", 300))) === "vpn", "a private pair is never called direct");
assert(verdict(summarizeStats([])) === "failed", "no selected pair is a failure");
assert(verdict(summarizeStats(stats("203.0.113.9", 5).slice(1).map((s) => s.id === "P" ? { ...s, nominated: true, state: "succeeded" } : s))) === "direct",
  "Firefox's nominated pair is used when there is no transport entry");

console.log(`\n${passed} passed, ${failed} failed`);
if (failed > 0) process.exit(1);
