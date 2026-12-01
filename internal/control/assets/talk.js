// Hold-to-talk on the camera page: the microphone goes to the camera's
// speaker over a WebSocket as 16 bit PCM, for as long as the button is held.
(function () {
  // The prefix the page is served under: "" at the root, or a proxy's or
  // Home Assistant ingress's path. layout.html puts it in a meta tag.
  var pageBase = (document.querySelector('meta[name="reostream-base"]') || {}).content || '';
  var btn = document.getElementById('talk-button');
  if (!btn) return;
  var status = document.getElementById('talk-status');
  var idle = 'Hold the button and speak.';
  function say(t) { status.textContent = t; }

  if (!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia)) {
    btn.disabled = true;
    say('This browser only allows the microphone on https or localhost. ' +
        'Open the page through an SSH tunnel (http://localhost:8562), or in Chrome add this ' +
        'address under chrome://flags/#unsafely-treat-insecure-origin-as-secure.');
    return;
  }

  var ws = null, ctx = null, src = null, proc = null, stream = null, held = false;

  // The page's players are muted while the button is held, and for a
  // moment after, so the talker does not hear themselves come back from
  // the camera's microphone: walkie-talkie style, as the Reolink app does.
  // The stream reaches the page about a second behind, and the camera
  // pauses its own sound for about 0.8 s when the talk session closes, at
  // the release; the wait covers both before each player gets back the
  // sound it had.
  var unmuteAfter = 2500, unmuteTimer = null, wasMuted = null;
  function muteLive() {
    clearTimeout(unmuteTimer);
    if (wasMuted) return;
    wasMuted = new Map();
    document.querySelectorAll('video').forEach(function (v) {
      wasMuted.set(v, v.muted);
      v.muted = true;
    });
  }
  function unmuteLiveSoon() {
    clearTimeout(unmuteTimer);
    unmuteTimer = setTimeout(function () {
      if (!wasMuted) return;
      wasMuted.forEach(function (m, v) { v.muted = m; });
      wasMuted = null;
    }, unmuteAfter);
  }

  function stop() {
    held = false;
    unmuteLiveSoon();
    btn.classList.remove('talking');
    if (proc) { proc.disconnect(); proc = null; }
    if (src) { src.disconnect(); src = null; }
    if (ctx) { ctx.close(); ctx = null; }
    if (stream) { stream.getTracks().forEach(function (t) { t.stop(); }); stream = null; }
    if (ws) { ws.close(); ws = null; }
  }

  async function start(e) {
    e.preventDefault();
    if (held) return;
    held = true;
    muteLive();
    btn.classList.add('talking');
    say('connecting...');
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } });
    } catch (err) {
      stop();
      say('microphone refused: ' + err.message);
      return;
    }
    if (!held) { stop(); say(idle); return; }

    ctx = new (window.AudioContext || window.webkitAudioContext)({ sampleRate: 16000 });
    var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    ws = new WebSocket(proto + '//' + location.host + pageBase + '/cameras/' +
      encodeURIComponent(btn.dataset.camera) + '/talk?rate=' + Math.round(ctx.sampleRate));
    ws.binaryType = 'arraybuffer';
    ws.onmessage = function (m) { if (typeof m.data === 'string') say(m.data); };
    ws.onclose = function () { if (held) say('the camera connection closed'); };

    src = ctx.createMediaStreamSource(stream);
    proc = ctx.createScriptProcessor(1024, 1, 1);
    proc.onaudioprocess = function (ev) {
      if (!ws || ws.readyState !== 1) return;
      var f = ev.inputBuffer.getChannelData(0);
      var out = new Int16Array(f.length);
      for (var i = 0; i < f.length; i++) {
        var v = Math.max(-1, Math.min(1, f[i]));
        out[i] = v < 0 ? v * 0x8000 : v * 0x7fff;
      }
      ws.send(out.buffer);
    };
    src.connect(proc);
    proc.connect(ctx.destination);
  }

  function release() { if (held) { stop(); say(idle); } }
  btn.addEventListener('pointerdown', start);
  btn.addEventListener('pointerup', release);
  btn.addEventListener('pointerleave', release);
  btn.addEventListener('pointercancel', release);
  btn.addEventListener('contextmenu', function (e) { e.preventDefault(); });
})();
