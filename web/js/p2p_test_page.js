/* p2p_test_page.js — wiring for p2p-test.html. Logic lives in p2p_probe.js. */
import { keepPublicCandidates, summarizeStats, verdict } from './p2p_probe.js';

// Contacted only after the user taps "Testar". go2rtc needs the phone's public
// address to open the path, and the daemon cannot supply it: every Funnel
// request reaches it as 127.0.0.1.
const STUN = 'stun:stun.l.google.com:19302';
const GATHER_MS = 5000;
const MEASURE_MS = 15000;

const $ = (id) => document.getElementById(id);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const TEXT = {
  direct: 'Conexão direta: o vídeo chegou sem relay.',
  'no-video': 'Conectou direto, mas sem vídeo. Provável codec não suportado (H.265).',
  failed: 'Sem conexão direta nesta rede. Aqui seria necessário o TURN.',
  source: 'O go2rtc não conseguiu entregar esta câmera ao navegador (formato de vídeo ou fonte mal configurada). Teste outra.',
  vpn: 'O caminho passou por rede local ou VPN. Desligue-as e repita.',
};

function status(text, kind = '') {
  $('status').textContent = text;
  $('status').dataset.kind = kind;
}

function show(rows) {
  $('results').replaceChildren(...rows.flatMap(([k, v]) => {
    const dt = document.createElement('dt');
    const dd = document.createElement('dd');
    dt.textContent = k;
    dd.textContent = v ?? '—';
    return [dt, dd];
  }));
}

async function api(path, options) {
  const res = await fetch(path, { credentials: 'same-origin', ...options });
  if (res.status === 401 || res.status === 403) throw new Error('Sem sessão. Entre pelo dl_conn, abra o Frigate e volte a esta página.');
  // go2rtc answers 500 when no source of the stream fits the browser or opens.
  if (res.status === 500) throw new Error(TEXT.source);
  if (!res.ok) throw new Error(`O servidor respondeu ${res.status}.`);
  return res;
}

async function loadCameras() {
  const streams = await (await api('/api/go2rtc/streams')).json();
  $('camera').replaceChildren(...Object.keys(streams).sort().map((name) => new Option(name, name)));
  $('run').disabled = false;
  status('Desligue o Wi-Fi e qualquer VPN, depois toque em Testar.');
}

function gathered(pc) {
  return Promise.race([sleep(GATHER_MS), new Promise((done) => {
    pc.addEventListener('icegatheringstatechange', () => {
      if (pc.iceGatheringState === 'complete') done();
    });
  })]);
}

async function run() {
  $('run').disabled = true;
  show([]);
  const video = $('video');
  const pc = new RTCPeerConnection({ iceServers: [{ urls: STUN }] });
  let firstFrame = null;
  const start = performance.now();
  const onFrame = () => { firstFrame ??= Math.round(performance.now() - start); };
  video.addEventListener('loadeddata', onFrame);
  pc.addEventListener('track', (e) => { video.srcObject = new MediaStream([e.track]); });
  try {
    status('Procurando um caminho direto…');
    pc.addTransceiver('video', { direction: 'recvonly' });
    const ready = gathered(pc);
    await pc.setLocalDescription(await pc.createOffer());
    await ready;
    const res = await api(`/api/go2rtc/webrtc?src=${encodeURIComponent($('camera').value)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/sdp' },
      body: pc.localDescription.sdp,
    });
    const { sdp, kept } = keepPublicCandidates(await res.text());
    await pc.setRemoteDescription({ type: 'answer', sdp });
    status('Medindo por 15 segundos…');
    await sleep(MEASURE_MS);
    const s = summarizeStats([...(await pc.getStats()).values()]);
    const result = verdict(s);
    status(TEXT[result], result === 'direct' ? 'ok' : 'error');
    show([
      ['Caminho', s.path && `${s.path.toUpperCase().replace('PRIVATE', 'rede local/VPN')} (${s.protocol})`],
      ['Primeiro quadro', firstFrame && `${firstFrame} ms`],
      ['Latência (RTT)', s.rttMs != null ? `${s.rttMs} ms` : null],
      ['Resolução', s.size],
      ['Quadros', s.frames],
      ['Pacotes perdidos', s.lost],
      ['Travamentos', s.freezes],
      ['Dados recebidos', `${(s.bytes / 1e6).toFixed(1)} MB`],
      ['Endereços públicos da casa', `${kept.ipv6} IPv6, ${kept.ipv4} IPv4`],
    ]);
  } catch (err) {
    status(err.message, 'error');
  } finally {
    pc.close();
    video.srcObject = null;
    video.removeEventListener('loadeddata', onFrame);
    $('run').disabled = false;
  }
}

$('run').addEventListener('click', run);
loadCameras().catch((err) => status(err.message, 'error'));
