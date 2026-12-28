// The app authenticates refreshTicket against Parley. The media node never
// renews a bearer itself, and a failed attempt never reuses a one-use ticket.
const terminal = new Set(['closed', 'removed', 'ended', 'replaced', 'waiting', 'unauthorized']);
const wait = ms => new Promise(resolve => setTimeout(resolve, ms));

// For same-origin app endpoints. A host endpoint must check the signed-in host;
// never use an application backend key in the browser.
export function ticketRefresher(path, credential) {
  const endpoint = new URL(path, location.href);
  if (endpoint.origin !== location.origin) throw Error('Ticket endpoint must be same-origin');
  return async ({signal}) => {
    const response = await fetch(endpoint, {method:'POST', signal, cache:'no-store', redirect:'error',
      headers: credential ? {Authorization:`Bearer ${credential}`} : {}});
    if ([401,403,404,410].includes(response.status)) {
      const reason = ({401:'unauthorized',403:'removed',404:'ended',410:'ended'})[response.status];
      throw Object.assign(Error(reason), {reason});
    }
    if (!response.ok) throw Error('Ticket service unavailable');
    return response.json();
  };
}

// One PC and one WS per attempt. A terminal signal wins even during negotiation.
function connect({url,token}, stream, ice, onTrack, onPermission) {
  const pc = new RTCPeerConnection(ice);
  let ws, finished=false, iceTimer, connected, done;
  const ready = new Promise(resolve => connected=resolve);
  const ended = new Promise(resolve => done=resolve);
  const timeout = setTimeout(()=>finish('network'), 20000);
  function finish(reason) {
    if (finished) return;
    finished=true; clearTimeout(timeout); clearTimeout(iceTimer);
    if(ws) ws.close(); pc.close(); connected(false); done(reason);
  }
  pc.ontrack=e=>{if(!finished) onTrack(new MediaStream([e.track]))};
  pc.onconnectionstatechange=()=>{
    if(finished)return;
    if(pc.connectionState==='connected'){clearTimeout(timeout);clearTimeout(iceTimer);connected(true)}
    else if(pc.connectionState==='failed')finish('network');
    else if(pc.connectionState==='disconnected'){clearTimeout(iceTimer);iceTimer=setTimeout(()=>finish('network'),3000)}
  };
  (async()=>{
    const track=stream.getAudioTracks()[0];
    pc.addTrack(track,stream);
    await pc.setLocalDescription(await pc.createOffer());
    if(pc.iceGatheringState!=='complete') await Promise.race([ended,new Promise(resolve=>{
      pc.onicegatheringstatechange=()=>{if(pc.iceGatheringState==='complete')resolve()};
    })]);
    if(finished)return;
    ws=new WebSocket(url);
    ws.onopen=()=>{if(!finished)ws.send(JSON.stringify({type:'offer',token,sdp:pc.localDescription.sdp}))};
    ws.onclose=()=>finish('network'); ws.onerror=()=>finish('network');
    ws.onmessage=async e=>{
      if(finished)return;
      try {
        const m=JSON.parse(e.data);
        if(m.type==='leave'){finish(terminal.has(m.reason)?m.reason:'closed');return}
        if(m.type!=='answer'&&m.type!=='permissions')throw Error('Unexpected RTC message');
        if(typeof m.microphone==='boolean')onPermission(m.microphone);
        if(m.type==='answer')await pc.setRemoteDescription({type:'answer',sdp:m.sdp});
      }catch{finish('network')}
    };
  })().catch(()=>finish('network'));
  return {pc,ready,ended,finish};
}

export async function joinVoice({url,token,stream,ice={},refreshTicket,onTrack,onState=()=>{},onPermission=()=>{},signal}) {
  let attempt, stopped=false, allowed=true, firstReady, firstError, refreshing;
  const initial=new Promise((resolve,reject)=>{firstReady=resolve;firstError=reject});
  const track=stream.getAudioTracks()[0];
  if(!track)throw Error('An audio track is required');
  const call={get pc(){return attempt?.pc},close:()=>stop('closed'),
    setMicrophone(enabled){track.enabled=Boolean(enabled)&&allowed&&!stopped;return track.enabled}};
  const abort=()=>stop('closed');
  function stop(reason){
    if(stopped)return;stopped=true;signal?.removeEventListener('abort',abort);
    refreshing?.abort();attempt?.finish(reason);track.enabled=false;onState(reason);firstError(Error(reason));
  }
  async function run(){
    let ticket={url,token}, tries=0, outage=0;
    while(!stopped){
      if(!ticket){
        if(!refreshTicket||tries>=6||Date.now()-outage>90000){stop('disconnected');return}
        onState('reconnecting');await wait(Math.min(5000,300*2**tries)*(0.8+Math.random()*0.4));
        if(stopped)return;tries++;refreshing=new AbortController();const timer=setTimeout(()=>refreshing?.abort(),6000);
        try{ticket=await refreshTicket({signal:refreshing.signal});if(stopped)return;
          if(ticket?.state==='waiting'){stop('waiting');return}
          if(ticket?.state==='syncing'){ticket=null;continue}
          if(ticket?.protocol!=='parley-rtc.v1'||!ticket.url||!ticket.token)throw Error('Invalid native ticket');
        }catch(e){ticket=null;if(terminal.has(e.reason)){stop(e.reason);return}continue}
        finally{clearTimeout(timer);refreshing=null}
      }
      attempt=connect(ticket,stream,ice,onTrack,mic=>{allowed=mic;if(!mic)track.enabled=false;onPermission(mic)});
      ticket=null;
      const up=await attempt.ready;
      if(stopped)return;
      if(up){onState('connected');firstReady(call)}
      const since=Date.now(),reason=await attempt.ended;
      if(stopped)return;
      if(terminal.has(reason)){stop(reason);return}
      // Only a stable connection resets the budget; rapid flapping is bounded.
      if(!outage||(up&&Date.now()-since>=10000)){outage=Date.now();tries=0}
    }
  }
  signal?.addEventListener('abort',abort,{once:true});if(signal?.aborted)abort();
  run().catch(()=>stop('disconnected'));
  return initial;
}
