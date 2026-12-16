---
type: task
title: "W22 — Direct camera path probe"
description: "Static page that measures, from the visitor's current network, whether a go2rtc camera stream arrives over a direct WebRTC path."
timestamp: 2026-12-16T00:00:00Z
---

# W22 — Direct camera path probe

## Origin

Funnel bandwidth is limited, so video should go direct and use a relay only as
a fallback. Whether mobile networks allow the direct path decides if a TURN
server is worth running; this page measures it. Temporary: remove it once the
question is answered or the probe becomes part of a real camera view.

## Items

- [x] **Page.** `web/p2p-test.html`, with logic in `web/js/p2p_probe.js`. No
  daemon change: signaling uses the existing session-protected
  `/api/go2rtc/webrtc` route of the hidden Frigate service.
- [x] **No false positives.** Private, CGNAT and VPN candidates are removed
  from go2rtc's answer, and a private selected pair is never reported as direct.
- [x] **Tests.** `web/tests/p2p_probe_tests.js`.
- [ ] **Measure on 4G/5G**, with Wi-Fi and VPN off.

## Security notes

- The static page is public like the rest of `web/`; it names no camera. The
  camera list and signaling both require a session.
- **Exception to the "no traffic outside relays and the tunnel" rule:** tapping
  "Testar" contacts Google's STUN server, which sees the visitor's IP. The page
  says so. A permanent feature should revisit this choice.
- Media does not cross the tunnel. It is encrypted with DTLS-SRTP, and the
  session check happens only at signaling time: logout does not end a stream.

## Cross-links

- [security.md](../concepts/security.md), [named-tunnel.md](../concepts/named-tunnel.md)
