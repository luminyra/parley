// Classify the selected pair of the local managed node. Chrome may learn its
// loopback address from the node's connectivity checks on a wildcard socket.
export function selectedLoopbackICE(pc, stats, rtp) {
  const pair = stats.get(stats.get(rtp.transportId)?.selectedCandidatePairId);
  const candidate = id => { const c=stats.get(id); return c && {type:c.candidateType,address:c.address,protocol:c.protocol}; };
  const local=candidate(pair?.localCandidateId), remote=candidate(pair?.remoteCandidateId);
  const {iceTransportPolicy:policy,iceServers}=pc.getConfiguration();
  const servers=iceServers.flatMap(s=>s.urls);
  let path;
  if(pair?.state==='succeeded' && remote?.type==='host' && [local,remote].every(c=>c?.address==='127.0.0.1' && c.protocol==='udp')) {
    if(policy==='all' && !servers.length && ['host','prflx'].includes(local.type)) path='direct';
    if(policy==='relay' && local.type==='relay' && servers.length===1 && /^turn:127[.]0[.]0[.]1:[0-9]+[?]transport=udp$/.test(servers[0])) path='relay';
  }
  return {path,state:pair?.state,local,remote,policy,servers};
}
