// Native managed meetings. One WebSocket carries the roster and signaling;
// each publication or subscription has exactly one unidirectional media line.
export const meetingProtocol = 'parley-rtc.v2';
const sources = new Set(['microphone', 'camera', 'screen']);
const terminal = new Set(['closed', 'removed', 'ended', 'replaced', 'unauthorized', 'waiting']);
// Close code for giving up on a socket while the call goes on.
const abandoned = 4000;
const aborted = () => new DOMException('Operation cancelled', 'AbortError');
// How loud a microphone counts as speech, on WebRTC's scale from 0 to 1, and
// how long a voice stays on after its last loud reading, in milliseconds.
const speechLevel = 0.02, speechHold = 700;
const stopTracks = stream => stream?.getTracks().forEach(track => track.stop());

function deferred() {
  let resolve, reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no });
  return {promise, resolve, reject};
}

function signalURL(ticket) {
  if (ticket?.protocol !== meetingProtocol || typeof ticket.token !== 'string' || !ticket.token) throw Error('Invalid native meeting ticket');
  const url = new URL(ticket.url);
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname);
  if (url.pathname !== '/rtc/v2' || url.username || url.password || url.search || url.hash || (url.protocol !== 'wss:' && !(url.protocol === 'ws:' && local))) throw Error('Invalid signaling URL');
  return url;
}

function pause(ms, signal) {
  return new Promise(resolve => {
    const finish = () => { clearTimeout(timer); signal.removeEventListener('abort', finish); resolve() };
    const timer = setTimeout(finish, ms);
    signal.addEventListener('abort', finish, {once:true});
    if (signal.aborted) finish();
  });
}

function gather(pc, signal) {
  return new Promise((resolve, reject) => {
    const check = () => {
      if (!signal.aborted && pc.iceGatheringState !== 'complete') return;
      pc.removeEventListener('icegatheringstatechange', check);
      signal.removeEventListener('abort', check);
      if (signal.aborted) reject(aborted()); else resolve();
    };
    pc.addEventListener('icegatheringstatechange', check);
    signal.addEventListener('abort', check, {once:true});
    check();
  });
}

function capture(source) {
  const devices = navigator.mediaDevices;
  if (!devices) throw Error('Media capture requires a secure context');
  if (source === 'screen') {
    if (!devices.getDisplayMedia) throw Error('Screen capture is unavailable');
    return devices.getDisplayMedia({video:true, audio:false});
  }
  return devices.getUserMedia(source === 'microphone' ? {audio:true} : {video:{width:{ideal:640}, height:{ideal:360}, frameRate:{ideal:20}}});
}

function captureUntilCancelled(source, signal) {
  // Browsers cannot dismiss an OS permission dialog programmatically. Settle
  // the operation on cancellation and release any stream returned afterwards.
  return new Promise((resolve, reject) => {
    if (signal.aborted) { reject(aborted()); return }
    const pending = capture(source);
    const cancel = () => reject(aborted());
    signal.addEventListener('abort', cancel, {once:true});
    pending.then(stream => {
      signal.removeEventListener('abort', cancel);
      if (signal.aborted) stopTracks(stream); else resolve(stream);
    }, error => { signal.removeEventListener('abort', cancel); reject(error) });
  });
}

// WebRTC measures the level of every microphone it sends or plays. Browsers
// that do not report it never make anybody speak.
async function audioLevel(pc) {
  try {
    for (const s of (await pc.getStats()).values()) {
      if ((s.type === 'inbound-rtp' || s.type === 'media-source') && s.kind === 'audio') return s.audioLevel ?? 0;
    }
  } catch { /* The connection is closing. */ }
  return 0;
}

function attempt(ticket, options, subscriptions) {
  const url = signalURL(ticket);
  const ready = deferred(), ended = deferred();
  const operations = new Map(), local = new Map(), remote = new Map();
  const audioQueue = new Map(), videoQueue = new Map(), backoff = new Map(), failed = new Set();
  let negotiations = 0, reconciling = false, preferAudio = true;
  const queueFor = source => source === 'microphone' ? audioQueue : videoQueue;
  const {autoSubscribe, overrides, preferences} = subscriptions;
  const adaptive = new Map(), confirmed = new Map();
  const voices = new Map(); // Who is speaking: sid to the time of the last loud reading.
  let listening = false;
  let tracks = new Map(), self, complete = false, heartbeat, lastMessage = Date.now();
  // A node that supports it lets a call whose socket broke continue on a new one.
  // Until then nothing is sent: resumed() makes up for it.
  let ws, online = false, resumption, outage, reopening;
  const timeout = setTimeout(() => finish('disconnected'), 15000);
  const send = m => { if (online) ws.send(JSON.stringify(m)) };

  const canAdapt = op => tracks.get(op.track)?.layered && !preferences.has(op.track);

  function useLowerLayer(id) {
    const policy = adaptive.get(id) ?? {wait:8};
    if (policy.probing) policy.wait = Math.min(32, policy.wait * 2);
    policy.probing = false; policy.layer = 'low'; adaptive.set(id, policy);
  }

  function assessVideo(op, inbound, now) {
    const previous = op.sample;
    if (previous && now - previous.time < 1000) return;
    // Chromium may omit the inbound report when the publisher has paused a RID.
    if (!inbound && (op.pc.connectionState !== 'connected' || op.source !== 'camera')) {
      op.sample = undefined; op.good = op.bad = 0; return;
    }
    const sample = {time:now, ssrc:inbound?.ssrc, nacks:inbound?.nackCount, packets:inbound?.packetsReceived ?? 0, lost:inbound?.packetsLost ?? 0,
      frames:inbound?.framesDecoded ?? 0, freezes:inbound?.freezeCount ?? 0, duration:inbound?.totalFreezesDuration ?? 0};
    op.sample = sample;
    if (!previous || now - previous.time > 2500) { op.good = op.bad = 0; return }
    const packets = sample.packets - previous.packets, frames = sample.frames - previous.frames;
    if (packets < 0 || frames < 0) { op.good = op.bad = 0; return }
    const lost = Math.max(0, sample.lost - previous.lost);
    // A stalled camera can still receive fragments; freezeCount may update only on recovery.
    // Before the first decoded frame, give arriving packets time to form a keyframe.
    const frozen = frames === 0 && ((op.source === 'camera' && (previous.frames > 0 || packets === 0)) ||
      sample.freezes > previous.freezes || sample.duration > previous.duration);
    const lossy = lost > 0 && lost / (packets + lost) >= 0.08;
    const impaired = frozen || lossy;
    // Only accelerate an established camera when the same receiver reports multiple
    // new losses and repeated retransmission requests during this sampling window.
    const congested = op.source === 'camera' && op.good > 0 && lossy && lost > 1 &&
      sample.ssrc != null && sample.ssrc === previous.ssrc && sample.nacks - previous.nacks >= 2;
    op.bad = impaired ? (op.bad || 0) + 1 : 0;
    op.good = !impaired && frames > 0 ? (op.good || 0) + 1 : 0;
    const policy = adaptive.get(op.track);
    const layer = confirmed.get(op.track);
    if (layer === 'high' && (op.bad >= 2 || congested)) {
      useLowerLayer(op.track);
    } else if (layer === 'low' && policy && op.good >= policy.wait) {
      policy.probing = true; policy.layer = 'high';
    } else {
      if (layer === 'high' && policy?.probing && op.good >= 8) adaptive.delete(op.track);
      return;
    }
    switchLayer(op.track, false, layer === 'low' ? 'healthy-windows' : congested ? 'loss-with-nacks' : 'impaired-windows');
  }

  async function observe(op) {
    if (!op.established || op.monitoring) return;
    op.monitoring = true;
    try {
      while (!op.abort.signal.aborted) {
        const first = !op.reported && (self.receptionReports || options.onDiagnostic) && performance.now() - op.started < 30000;
        if (!first && !canAdapt(op)) return;
        let stats;
        try { stats = await op.pc.getStats() } catch { op.sample = undefined; op.good = op.bad = 0 }
        if (op.abort.signal.aborted) return;
        const now = performance.now(), elapsedMs = Math.round(now - op.started);
        if (stats) {
          let inbound, path = 'unknown';
          for (const s of stats.values()) {
            if (s.type === 'inbound-rtp' && (!s.kind || s.kind === (op.source === 'microphone' ? 'audio' : 'video'))) inbound = s;
            if (first && s.type === 'transport') {
              const pair = stats.get(s.selectedCandidatePairId);
              const kinds = [stats.get(pair?.localCandidateId)?.candidateType, stats.get(pair?.remoteCandidateId)?.candidateType];
              if (kinds.includes('relay')) path = 'relay'; else if (kinds.every(Boolean)) path = 'direct';
            }
          }
          if (first && elapsedMs <= 30000 && (op.source === 'microphone' ? inbound?.totalSamplesReceived > inbound?.concealedSamples : inbound?.framesDecoded > 0)) {
            op.reported = true;
            if (self.receptionReports) op.report = {elapsedMs, path};
            if (self.receptionReports && ws?.readyState === WebSocket.OPEN) send({type:'first-media', id:op.id, first:{elapsedMs, path}});
            options.onDiagnostic?.({type:'first-media', identity:op.identity, source:op.source, elapsedMs, path});
          }
          if (!op.abort.signal.aborted && !op.pendingLayer && canAdapt(op)) assessVideo(op, inbound, now);
        }
        if (op.abort.signal.aborted) return;
        await pause(first && !op.reported && elapsedMs < 3000 ? 200 : 1000, op.abort.signal);
      }
    } finally { op.monitoring = false }
  }

  // One loop reads all microphones, and only while there are any and the caller
  // wants to know. It slows down in large calls.
  async function listen() {
    if (listening || !options.onSpeaking) return;
    listening = true;
    try {
      while (!complete) {
        const microphones = [...operations.values()].filter(op => op.source === 'microphone' && op.established);
        if (!microphones.length) return;
        const levels = await Promise.all(microphones.map(op =>
          Promise.race([audioLevel(op.pc), pause(1000, op.abort.signal)])));
        if (complete) return;
        const now = performance.now();
        let changed = false;
        for (const [i, op] of microphones.entries()) {
          if (operations.get(op.id) !== op || op.pc.connectionState !== 'connected') continue;
          if (levels[i] > speechLevel) { changed ||= !voices.has(op.sid); voices.set(op.sid, now) }
          else if (now - voices.get(op.sid) >= speechHold) changed = voices.delete(op.sid);
        }
        if (changed) options.onSpeaking([...voices.keys()]);
        await new Promise(next => setTimeout(next, Math.max(250, 25 * microphones.length)));
      }
    } finally { listening = false }
  }
  function silence(op) {
    if (op.source === 'microphone' && voices.delete(op.sid)) options.onSpeaking([...voices.keys()]);
  }

  function drop(op, notify, error = aborted()) {
    if (operations.get(op.id) !== op) return;
    operations.delete(op.id);
    (op.publishing ? local : remote).delete(op.publishing ? op.source : op.track);
    op.abort.abort();
    clearTimeout(op.timeout); clearTimeout(op.iceTimeout); clearTimeout(op.pendingLayer?.timer);
    if (notify && op.sent && ws?.readyState === WebSocket.OPEN) {
      try { send({type:'drop', id:op.id}) } catch { /* Socket cleanup still releases local devices. */ }
    }
    stopTracks(op.stream);
    op.pc?.close(); op.answer.reject(error);
    if (op.publishing) options.onLocalTrack?.({source:op.source, stream:null});
    else if (op.stream) options.onTrack?.({identity:op.identity, source:op.source, id:op.track, stream:null});
    silence(op);
  }

  function finish(reason) {
    if (complete) return;
    complete = true; clearTimeout(timeout); clearInterval(heartbeat); clearTimeout(reopening);
    audioQueue.clear(); videoQueue.clear(); tracks = new Map();
    for (const timer of backoff.values()) clearTimeout(timer);
    backoff.clear(); failed.clear(); ws?.close();
    if (voices.size) { voices.clear(); options.onSpeaking([]) }
    for (const op of operations.values()) drop(op, false);
    options.onParticipants?.([]);
    ready.resolve(false); ended.resolve(reason);
  }

  function newOperation(publishing, source, track, identity) {
    const op = {id:crypto.randomUUID(), started:performance.now(), publishing, source, track, identity, sid:publishing ? self.sid : tracks.get(track)?.sid, abort:new AbortController(), answer:deferred()};
    // The caller may still be in the system capture picker when the socket closes.
    op.answer.promise.catch(() => {});
    operations.set(op.id, op);
    (publishing ? local : remote).set(publishing ? source : track, op);
    return op;
  }

  function endConnectedPeriod(op) {
    if (op.job && op.connectedAt != null && performance.now() - op.connectedAt >= 10000) op.job.retries = 0;
    op.connectedAt = undefined;
  }

  function fail(op, notify, error, retryable = false) {
    if (operations.get(op.id) !== op) return;
    endConnectedPeriod(op);
    const job = op.job, id = op.track;
    if (op.layer === 'high' && adaptive.get(id)?.probing && canAdapt(op)) {
      useLowerLayer(id); drop(op, notify, error);
      if (!complete && wantsTrack(id) && tracks.has(id)) subscribe(id, tracks.get(id));
      return;
    }
    const retry = job && retryable && job.retries < 4;
    if (retry) {
      const delay = 350 * 2 ** job.retries++ * (0.8 + Math.random() * 0.4);
      backoff.set(id, setTimeout(() => { backoff.delete(id); queueFor(job.source).set(id,job); drain() }, delay));
    } else if (job) failed.add(id);
    drop(op, notify, error);
    if (!retry && (job || op.established)) options.onError?.(job ? Object.assign(error, {trackId:id}) : error);
  }

  async function negotiate(op) {
    const signal = op.abort.signal;
    try {
      if (op.publishing) {
        const stream = await captureUntilCancelled(op.source, signal);
        if (signal.aborted) { stopTracks(stream); throw aborted() }
        op.stream = stream;
      }
      let pc = op.pc = new RTCPeerConnection(options.ice), prepared = false;
      op.timeout = setTimeout(() => fail(op, true, Error('Media negotiation timed out'), true), 25000);
      const kind = op.source === 'microphone' ? 'audio' : 'video';
      if (op.publishing) {
        const track = op.stream.getTracks().find(t => t.kind === kind && t.readyState === 'live');
        if (!track) throw Error('Capture did not return a live track');
        track.onended = () => drop(op, true);
        const init = {direction:'sendonly', streams:[op.stream]};
        const {width, height} = (kind === 'video' && self.videoLayers && track.getSettings?.()) || {};
        // Chromium may offer both RIDs for small captures but send only the lowest one.
        if (Math.min(width, height) >= 270 && Math.max(width, height) >= 480) {
          try {
            const codecs = globalThis.RTCRtpSender?.getCapabilities?.('video')?.codecs ?? [];
            if (codecs.some(c => c.mimeType.toLowerCase() === 'video/vp8')) {
              // Keep the additional low stream inexpensive on a shared uplink.
              const low = {rid:'low', scaleResolutionDownBy:2, maxFramerate:10, maxBitrate:Math.min(320000, Math.round(width * height / 3))};
              const tx = pc.addTransceiver(track, {...init, sendEncodings:[low,{rid:'high',scaleResolutionDownBy:1}]});
              tx.setCodecPreferences(codecs.filter(c => ['video/vp8','video/rtx'].includes(c.mimeType.toLowerCase())));
              const offer = await pc.createOffer();
              if (!/^a=simulcast:send low;high\r?$/m.test(offer.sdp)) throw Error('Simulcast offer unavailable');
              await pc.setLocalDescription(offer); prepared = true;
            }
          } catch {
            if (signal.aborted) throw aborted();
            // Retry locally with the same capture when the browser cannot offer both RIDs.
            pc.close(); pc = op.pc = new RTCPeerConnection(options.ice);
          }
        }
        if (signal.aborted) throw aborted();
        if (!prepared) pc.addTransceiver(track, init);
      } else {
        pc.addTransceiver(kind, {direction:'recvonly'});
        pc.ontrack = event => {
          if (signal.aborted || event.track.kind !== kind) return;
          op.stream = new MediaStream([event.track]);
          event.track.onended = () => fail(op, true, Error('Remote media track ended'), true);
          options.onTrack?.({identity:op.identity, source:op.source, id:op.track, stream:op.stream});
        };
      }
      pc.onconnectionstatechange = () => {
        clearTimeout(op.iceTimeout);
        if (pc.connectionState === 'connected') { op.connectedAt ??= performance.now(); return }
        endConnectedPeriod(op); silence(op);
        if (pc.connectionState === 'failed') fail(op, true, Error('Media connection failed'), true);
        if (pc.connectionState === 'disconnected') op.iceTimeout = setTimeout(() => fail(op, true, Error('Media connection disconnected'), true), 6000);
      };
      if (!prepared) await pc.setLocalDescription(await pc.createOffer());
      await gather(pc, signal);
      if (signal.aborted) throw aborted();
      const message = op.publishing ? {type:'publish', source:op.source} : {type:'subscribe', track:op.track};
      if (!op.publishing && kind === 'video' && self.layerSwitch) message.layerSwitch = true;
      if (op.layer) message.layer = op.layer; // The first default offer also works for legacy single-layer publications.
      op.offer = {...message, id:op.id, sdp:pc.localDescription.sdp};
      send(op.offer); op.sent = true;
      const {sdp,layer,layerSwitch} = await op.answer.promise;
      if (signal.aborted) throw aborted();
      if (!op.publishing) confirmed.set(op.track, layer === 'low' || layer === 'high' ? layer : op.layer || 'high');
      op.layerSwitch = message.layerSwitch === true && layerSwitch === true;
      op.receivingDefaultLow = !op.publishing && !op.layer && layer === 'low';
      await pc.setRemoteDescription({type:'answer', sdp});
      if (signal.aborted) throw aborted();
      clearTimeout(op.timeout); op.established = true;
      if (op.publishing) options.onLocalTrack?.({source:op.source, stream:op.stream});
      else {
        if (op.receivingDefaultLow) restoreHigh(op.track, tracks.get(op.track));
        if (!signal.aborted) void observe(op).catch(() => {});
      }
      if (op.source === 'microphone') void listen();
    } catch (error) {
      fail(op, true, error);
      if (op.publishing) throw error; // setSource() exposes capture and negotiation errors to its caller.
    }
  }

  function setSource(source, enabled) {
    if (!sources.has(source) || !self || complete) return Promise.reject(Error('Source unavailable'));
    const old = local.get(source);
    if (!enabled) { if (old) drop(old, true); return Promise.resolve() }
    if (old) return old.work;
    const op = newOperation(true, source);
    return op.work = negotiate(op);
  }

  const wantsTrack = id => autoSubscribe ? !overrides.has(id) : overrides.has(id);
  function cancelSubscription(id) {
    audioQueue.delete(id); videoQueue.delete(id); clearTimeout(backoff.get(id)); backoff.delete(id); failed.delete(id);
    const op = remote.get(id); if (op) drop(op, true);
  }
  function drain() {
    // Alternate under contention so a large roster cannot bury speech or video behind the other.
    while (!complete && !reconciling && negotiations < 4 && (audioQueue.size || videoQueue.size)) {
      const queue = audioQueue.size && (preferAudio || !videoQueue.size) ? audioQueue : videoQueue;
      const [id, job] = queue.entries().next().value; queue.delete(id);
      if (!wantsTrack(id) || remote.has(id)) continue;
      preferAudio = queue !== audioQueue;
      const op = newOperation(false, job.source, id, job.identity);
      op.layer = preferences.get(id) === 'low' && tracks.get(id)?.hasLow ? 'low' : adaptive.get(id)?.layer || (job.requireHigh ? 'high' : undefined);
      op.job = job; negotiations++;
      void negotiate(op).finally(() => { negotiations--; drain() });
    }
  }
  function subscribe(id, track, requireHigh = false) {
    const queue = queueFor(track.source);
    if (remote.has(id) || queue.has(id) || backoff.has(id) || failed.has(id)) return;
    queue.set(id, {source:track.source, identity:track.identity, retries:0, requireHigh}); drain();
  }

  function replaceSubscription(id, requireHigh) {
    cancelSubscription(id);
    if (!complete && wantsTrack(id) && tracks.has(id)) subscribe(id, tracks.get(id), requireHigh);
  }
  function switchLayer(id, requireHigh = false, reason) {
    const op = remote.get(id), from = confirmed.get(id), to = preferences.get(id) || adaptive.get(id)?.layer || 'high';
    if (op?.pendingLayer?.to === to) return;
    if (op && from && from !== to) options.onDiagnostic?.({type:'layer-switch', trackId:id, source:op.source, identity:op.identity, from, to, reason});
    if (!op?.established || !op.layerSwitch || op.request === 0xffffffff) { replaceSubscription(id, requireHigh); return }
    requestLayer(op, to);
  }
  function requestLayer(op, to) {
    const id = op.track;
    op.receivingDefaultLow = false;
    clearTimeout(op.pendingLayer?.timer);
    if (!online) { op.pendingLayer = {to}; return }
    const request = op.request = (op.request || 0) + 1;
    // Give the node's four-second keyframe wait time to return its rejection.
    const timer = setTimeout(() => replaceSubscription(id, to === 'high'), 5000);
    op.pendingLayer = {request, to, timer};
    try { send({type:'set-layer', id:op.id, layer:to, request}) } catch { replaceSubscription(id, to === 'high') }
  }
  function layerResponse(op, m) {
    const pending = op.pendingLayer;
    if (!pending || pending.request !== m.request || pending.to !== m.layer) return;
    clearTimeout(pending.timer); op.pendingLayer = undefined;
    if (m.type === 'layer-rejected') { replaceSubscription(op.track, pending.to === 'high'); return }
    op.layer = pending.to; confirmed.set(op.track, op.layer);
    op.sample = undefined; op.good = op.bad = 0;
    if (canAdapt(op)) void observe(op).catch(() => {});
  }
  function restoreHigh(id, track) {
    const op = remote.get(id);
    if (!track?.hasHigh || !op?.receivingDefaultLow || !op.established || preferences.get(id) === 'low' || !wantsTrack(id)) return false;
    switchLayer(id, true);
    return true;
  }

  function update(participants) {
    if (!self || !Array.isArray(participants)) throw Error('Invalid roster');
    const next = new Map();
    for (const p of participants) {
      if (typeof p.identity !== 'string' || !p.identity || !p.sid || !Array.isArray(p.tracks)) throw Error('Invalid participant');
      for (const t of p.tracks) {
        if (!t.id || !sources.has(t.source) || next.has(t.id)) throw Error('Invalid track');
        if (t.layers !== undefined && (!self.videoLayers || t.source === 'microphone' || !Array.isArray(t.layers) || !t.layers.every(l => l === 'low' || l === 'high'))) delete t.layers;
        const hasHigh = t.layers?.includes('high'), hasLow = t.layers?.includes('low');
        next.set(t.id, {identity:p.identity, sid:p.sid, source:t.source, layered:hasHigh && hasLow, hasHigh, hasLow});
      }
    }
    tracks = subscriptions.known = next;
    reconciling = true;
    for (const map of [remote, audioQueue, videoQueue, backoff, failed]) for (const id of map.keys()) if (!tracks.has(id)) cancelSubscription(id);
    for (const id of overrides) if (!tracks.has(id)) overrides.delete(id);
    for (const id of confirmed.keys()) if (!tracks.has(id)) confirmed.delete(id);
    for (const id of adaptive.keys()) if (!tracks.get(id)?.layered) adaptive.delete(id);
    for (const id of preferences.keys()) if (!tracks.get(id)?.hasLow && !tracks.get(id)?.hasHigh) {
      preferences.delete(id);
      if (remote.get(id)?.layer === 'low') cancelSubscription(id);
    }
    options.onParticipants?.(participants);
    const candidates = autoSubscribe ? tracks.keys() : overrides;
    for (const id of candidates) {
      const track = tracks.get(id);
      if (track.identity === self.identity || !wantsTrack(id) || restoreHigh(id, track)) continue;
      const op = remote.get(id);
      if (op && track.hasLow && preferences.get(id) === 'low' && op.layer !== 'low') switchLayer(id);
      else if (!op) subscribe(id, track);
      else if (op.established && !op.monitoring && canAdapt(op)) void observe(op).catch(() => {});
    }
    reconciling = false; drain();
  }

  function open(hello) {
    const socket = ws = new WebSocket(url);
    socket.onopen = () => { if (!complete && ws === socket) socket.send(JSON.stringify(hello())) };
    socket.onclose = socket.onerror = event => { if (ws === socket) lost(event?.code) };
    socket.onmessage = event => { if (ws === socket) receive(event) };
  }
  function beat() {
    lastMessage = Date.now(); clearInterval(heartbeat);
    heartbeat = setInterval(() => {
      if (Date.now() - lastMessage > 75000) lost();
      else if (ws?.readyState === WebSocket.OPEN) send({type:'ping'});
    }, 20000);
  }
  function lost(code) {
    if (complete) return;
    // The node ended the connection itself, or goes away with all its calls.
    if (!resumption || code === 1000 || code === 1001) { finish('disconnected'); return }
    if (!outage) {
      outage = {started:performance.now(), tries:0};
      online = false; clearInterval(heartbeat);
      for (const op of operations.values()) clearTimeout(op.pendingLayer?.timer);
      options.onState?.('reconnecting');
      if (complete) return;
    }
    const socket = ws; ws = undefined;
    try { socket?.close(abandoned) } catch { /* It never opened. */ }
    clearTimeout(reopening);
    if (performance.now() - outage.started >= resumption.ms) { finish('disconnected'); return }
    reopening = setTimeout(() => {
      reopening = setTimeout(lost, 4000);
      open(() => ({type:'resume', token:resumption.token, pipes:[...operations.values()].filter(op => op.answered).map(op => op.id)}));
    }, outage.tries ? Math.min(2000, 200 * 2 ** outage.tries) : 0);
    outage.tries++;
  }
  // Messages in flight were lost with the socket. Both sides dropped the media
  // connections that the other one did not name.
  function resumed(pipes) {
    if (!outage || !Array.isArray(pipes)) throw Error('Unexpected resumption');
    clearTimeout(reopening);
    const {started} = outage, live = new Set(pipes);
    outage = undefined; online = true; beat();
    for (const id of live) if (!operations.has(id)) send({type:'drop', id});
    for (const op of [...operations.values()]) {
      if (op.answered) {
        if (!live.has(op.id)) {
          if (op.publishing) drop(op, false); else fail(op, false, Error('Media connection lost'), true);
          continue;
        }
        if (op.report) send({type:'first-media', id:op.id, first:op.report});
        if (op.pendingLayer) requestLayer(op, op.pendingLayer.to);
      } else if (op.sent) send(op.offer);
    }
    options.onDiagnostic?.({type:'reconnected', elapsedMs:Math.round(performance.now() - started), resumed:true});
    options.onState?.('connected');
  }
  const receive = event => {
    if (complete) return;
    try {
      const m = JSON.parse(event.data);
      lastMessage = Date.now();
      if (m.type === 'leave') { finish(terminal.has(m.reason) ? m.reason : 'disconnected'); return }
      if (m.type === 'joined' && !self && typeof m.identity === 'string' && m.identity && m.sid) {
        if (subscriptions.identity !== m.identity) {
          overrides.clear(); preferences.clear(); subscriptions.known.clear(); subscriptions.identity = m.identity;
        }
        self = {identity:m.identity, sid:m.sid, receptionReports:m.receptionReports === true, videoLayers:m.videoLayers === true, layerSwitch:m.videoLayers === true && m.layerSwitch === true}; clearTimeout(timeout);
        if (typeof m.resume === 'string' && m.resume && m.resumeMs > 0) resumption = {token:m.resume, ms:m.resumeMs};
        online = true; beat();
        ready.resolve(true); return;
      }
      if (!self) throw Error('Join rejected');
      if (m.type === 'resumed') { resumed(m.pipes); return }
      if (m.type === 'state') { update(m.participants); return }
      if (m.type === 'pong') return;
      if (!['answer','drop','error','layer-changed','layer-rejected'].includes(m.type)) throw Error('Unexpected signaling message');
      const op = operations.get(m.id);
      if (!op) return; // Late response for a cancelled capture or vanished track.
      if (m.type === 'layer-changed' || m.type === 'layer-rejected') layerResponse(op, m);
      else if (m.type === 'answer' && typeof m.sdp === 'string') { op.answered = true; op.answer.resolve(m) }
      else if (m.type === 'error') fail(op, false, Error(m.reason || 'Media rejected'), ['busy','transport_failed','connect_timeout'].includes(m.reason));
      else drop(op, false);
    } catch { finish('disconnected') }
  };
  open(() => ({type:'join', token:ticket.token, resumable:true}));
  return {ready:ready.promise, ended:ended.promise, finish, setSource, get identity(){return self?.identity},
    actualLayer:id => confirmed.get(id),
    changeLayer(id) {
      adaptive.delete(id);
      if (!self || complete || !tracks.get(id)?.layered || !wantsTrack(id)) return;
      const op = remote.get(id), target = preferences.get(id) || 'high';
      if (op && !op.pendingLayer && (confirmed.get(id) ?? op.layer ?? 'high') === target && (op.layer ?? 'high') === target) {
        op.good = op.bad = 0; op.sample = undefined;
        if (canAdapt(op)) void observe(op).catch(() => {});
      } else switchLayer(id);
    },
    setSubscription(id, enabled) {
      if (!self || complete) return;
      const track = tracks.get(id);
      if (!track || track.identity === self.identity) return;
      if (enabled) { failed.delete(id); subscribe(id, track) } else { adaptive.delete(id); confirmed.delete(id); cancelSubscription(id) }
    }};
}

// Pass a short-lived personal ticket. Reconnects require a new ticket from the
// business backend; cameras and screen sharing stay off after losing a socket.
export async function joinMeeting(options) {
  // An exception in a UI event listener must never prevent device teardown.
  options = {...options};
  for (const name of ['onParticipants','onTrack','onLocalTrack','onState','onError','onDiagnostic','onSpeaking']) {
    const listener = options[name];
    if (listener) options[name] = (...args) => {
      try { listener(...args) } catch (error) { globalThis.reportError?.(error) }
    };
  }
  const abort = new AbortController(), first = deferred();
  // The last validated roster lets the user change a known track while a ticket is refreshing.
  const subscriptions = {identity:undefined, known:new Map(), overrides:new Set(), preferences:new Map(), autoSubscribe:options.autoSubscribe !== false};
  let current, stopped = false;
  const stop = reason => {
    if (stopped) return;
    stopped = true; abort.abort(); current?.finish(reason); subscriptions.overrides.clear(); subscriptions.preferences.clear(); subscriptions.known.clear();
    options.signal?.removeEventListener('abort', close);
    options.onState?.(reason); first.reject(Object.assign(Error(reason), {reason}));
  };
  const close = () => stop('closed');
  const call = {close, get identity(){return current?.identity},
    setSource:(source, enabled) => current ? current.setSource(source, enabled) : Promise.reject(Error('Disconnected')),
    getVideoLayer:id => current?.actualLayer(id) ?? subscriptions.preferences.get(id) ?? 'high',
    getVideoLayerPreference:id => subscriptions.preferences.get(id) ?? 'auto',
    setVideoLayer(id, layer) {
      if (!['auto','low','high'].includes(layer)) throw RangeError('Unknown video layer');
      const track = subscriptions.known.get(id);
      if (stopped || !track?.layered || track.identity === subscriptions.identity || call.getVideoLayerPreference(id) === layer) return;
      if (layer === 'auto') subscriptions.preferences.delete(id); else subscriptions.preferences.set(id, layer);
      current?.changeLayer(id);
    },
    setSubscription(id, enabled) {
      const track = subscriptions.known.get(id);
      if (stopped || !track || track.identity === subscriptions.identity) return;
      if (enabled === subscriptions.autoSubscribe) subscriptions.overrides.delete(id); else subscriptions.overrides.add(id);
      current?.setSubscription(id, enabled);
    }};
  async function run() {
    let ticket = options.ticket, retries = 0;
    let started = performance.now(), joined = false;
    options.onState?.('connecting');
    while (!stopped) {
      if (!ticket) {
        if (!options.refreshTicket || retries >= 5) { stop('disconnected'); return }
        options.onState?.('reconnecting');
        await pause(Math.min(5000, 400 * (2 ** retries++)), abort.signal);
        if (stopped) return;
        try {
          ticket = await options.refreshTicket({signal:AbortSignal.any([abort.signal, AbortSignal.timeout(6000)])});
          if (ticket?.state === 'waiting') { stop('waiting'); return }
          if (ticket?.state === 'syncing') { ticket = null; continue }
        } catch (error) {
          if (terminal.has(error.reason)) { stop(error.reason); return }
          continue;
        }
        if (stopped) return;
      }
      const a = current = attempt(ticket, options, subscriptions); ticket = null;
      const up = await a.ready, since = Date.now();
      if (stopped) return;
      if (up) {
        options.onDiagnostic?.({type:joined ? 'reconnected' : 'joined', elapsedMs:Math.round(performance.now() - started)});
        joined = true; options.onState?.('connected'); first.resolve(call);
      }
      const reason = await a.ended;
      current = undefined;
      if (stopped) return;
      if (terminal.has(reason)) { stop(reason); return }
      if (up) started = performance.now();
      if (up && Date.now() - since >= 10000) retries = 0;
    }
  }
  options.signal?.addEventListener('abort', close, {once:true});
  if (options.signal?.aborted) close();
  else run().catch(error => { options.onError?.(error); stop('disconnected') });
  return first.promise;
}
