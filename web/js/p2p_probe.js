/* p2p_probe.js — pure logic behind p2p-test.html.
 *
 * The page answers one question: from the network the phone is on right now,
 * does a camera stream arrive over a direct path? Two things can fake a "yes":
 * go2rtc advertises every address the host has (LAN, VLANs, VPN), so a phone
 * on Wi-Fi or with a VPN up connects through one of those. Non-public remote
 * candidates are therefore dropped before the answer is applied.
 */

/** Classify a literal address: "ipv4" / "ipv6" when public, else "private". */
export function addressKind(address) {
  const a = String(address || '').toLowerCase().replace(/^\[|\]$/g, '');
  if (a.includes(':')) {
    // Only 2000::/3 is global unicast; ULA (Tailscale included), link-local,
    // loopback and v4-mapped addresses all fall outside it.
    return /^[23][0-9a-f]{3}:/.test(a) ? 'ipv6' : 'private';
  }
  const p = a.split('.');
  if (p.length !== 4 || p.some((o) => !/^\d{1,3}$/.test(o) || Number(o) > 255)) return 'private';
  const [x, y] = p.map(Number);
  const reserved = x === 0 || x === 10 || x === 127 || x >= 224 ||
    (x === 100 && y >= 64 && y <= 127) || // CGNAT, Tailscale and Twingate
    (x === 169 && y === 254) || (x === 172 && y >= 16 && y <= 31) || (x === 192 && y === 168);
  return reserved ? 'private' : 'ipv4';
}

/** Drop non-public candidates from an SDP answer. */
export function keepPublicCandidates(sdp) {
  const kept = { ipv4: 0, ipv6: 0 };
  const lines = String(sdp).split(/\r?\n/).filter((line) => {
    if (!line.startsWith('a=candidate:')) return true;
    const kind = addressKind(line.split(' ')[4]);
    if (kind === 'private') return false;
    kept[kind]++;
    return true;
  });
  return { sdp: lines.join('\r\n'), kept };
}

/** Reduce a getStats() report (array of stats) to what the page displays. */
export function summarizeStats(stats) {
  const byId = new Map(stats.map((s) => [s.id, s]));
  const transport = stats.find((s) => s.type === 'transport' && s.selectedCandidatePairId);
  const pair = transport
    ? byId.get(transport.selectedCandidatePairId)
    // Firefox has no selectedCandidatePairId; it flags the pair instead.
    : stats.find((s) => s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded');
  const remote = pair && byId.get(pair.remoteCandidateId);
  const video = stats.find((s) => s.type === 'inbound-rtp' && s.kind === 'video');
  return {
    path: remote ? addressKind(remote.address) : null,
    protocol: remote?.protocol ?? null,
    rttMs: pair?.currentRoundTripTime != null ? Math.round(pair.currentRoundTripTime * 1000) : null,
    frames: video?.framesDecoded ?? 0,
    lost: video?.packetsLost ?? 0,
    freezes: video?.freezeCount ?? null,
    bytes: video?.bytesReceived ?? 0,
    size: video?.frameWidth ? `${video.frameWidth}x${video.frameHeight}` : null,
  };
}

/** "direct" | "no-video" | "failed" | "vpn" */
export function verdict(summary) {
  if (!summary.path) return 'failed';
  if (summary.path === 'private') return 'vpn';
  return summary.frames > 0 ? 'direct' : 'no-video';
}
