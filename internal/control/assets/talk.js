// Hold-to-talk on the camera page: the microphone goes to the camera's
// speaker over a WebSocket as 16 bit PCM while the button is held, and the
// camera's own sound, echo removed, comes back over it while it is open.
(function () {
  // The prefix the page is served under: "" at the root, or a proxy's or
  // Home Assistant ingress's path. layout.html puts it in a meta tag.
  var pageBase = (document.querySelector('meta[name="reostream-base"]') || {}).content || '';
  var btn = document.getElementById('talk-button');
  if (!btn) return;
  var status = document.getElementById('talk-status');
  var idle = 'Hold the button and speak.';
  function say(t) { status.textContent = t; }
  // What went wrong here also goes to reostream's log, under the camera,
  // so a problem report needs the log and not the browser's console (#55).
  function report(msg) {
    try {
      fetch(pageBase + '/cameras/' + encodeURIComponent(btn.dataset.camera) + '/talk/report',
        {method: 'POST', body: new URLSearchParams({m: msg + ' (' + navigator.userAgent + ')'})}).catch(function () {});
    } catch (e) {}
  }

  if (!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia)) {
    btn.disabled = true;
    say('This browser only allows the microphone on https or localhost. ' +
        'Open the page through an SSH tunnel (http://localhost:8562), or in Chrome add this ' +
        'address under chrome://flags/#unsafely-treat-insecure-origin-as-secure.');
    return;
  }

  var ws = null, ctx = null, src = null, proc = null, stream = null, held = false;
  var opening = false, playAt = 0, frames = 0;

  // The session stays open after the button is let go, until the page is
  // left or hidden, so pressing again is instant: a new one costs a login
  // to the camera, and the camera pauses its own sound each time one opens
  // and closes. It closes when the page is hidden because a camera takes
  // one talk session at a time, and a tab left open would otherwise keep
  // Frigate and the Home app from talking through it.

  // While the session is open, the page's players are muted: their sound
  // is the camera's stream, which carries the talker's voice back from the
  // camera's microphone. In their place the page plays what the server
  // sends over the talk connection, the camera's microphone from its talk
  // return with the talker's voice already silenced, so the person at the
  // camera is heard while talking and the talker is not.
  var wasMuted = null;
  function muteLive() {
    if (wasMuted) return;
    wasMuted = new Map();
    document.querySelectorAll('video').forEach(function (v) {
      wasMuted.set(v, v.muted);
      v.muted = true;
    });
  }
  function unmuteLive() {
    if (!wasMuted) return;
    wasMuted.forEach(function (m, v) { v.muted = m; });
    wasMuted = null;
  }

  // Plays one block of the camera's sound, 16 bit mono at 16 kHz, after
  // the last, with a little lead so blocks arriving unevenly join up.
  function play(buf) {
    if (!ctx) return;
    var pcm = new Int16Array(buf);
    var ab = ctx.createBuffer(1, pcm.length, 16000);
    var ch = ab.getChannelData(0);
    for (var i = 0; i < pcm.length; i++) ch[i] = pcm[i] / 32768;
    var node = ctx.createBufferSource();
    node.buffer = ab;
    node.connect(ctx.destination);
    var now = ctx.currentTime;
    if (playAt < now + 0.05) playAt = now + 0.15;
    node.start(playAt);
    playAt += ab.duration;
  }

  function closeAll() {
    opening = false;
    held = false;
    btn.classList.remove('talking');
    if (proc) { proc.disconnect(); proc = null; }
    if (src) { src.disconnect(); src = null; }
    if (stream) { stream.getTracks().forEach(function (t) { t.stop(); }); stream = null; }
    if (ws) { var w = ws; ws = null; w.close(); }
    if (ctx) { ctx.close(); ctx = null; }
    unmuteLive();
  }

  async function open() {
    opening = true;
    say('connecting...');
    try {
      // A browser can sit on the request forever when the system's
      // microphone is in a bad state; give up and say so rather than
      // leaving the button stuck on "connecting".
      stream = await Promise.race([
        navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } }),
        new Promise(function (_, no) {
          setTimeout(function () { no(new Error("the microphone didn't start; check the system's input device")); }, 8000);
        }),
      ]);
    } catch (err) {
      opening = false;
      closeAll();
      say('microphone refused: ' + err.message);
      report('microphone refused: ' + err.message);
      return;
    }
    if (!held) {
      // Let go while the browser was still asking for the microphone.
      opening = false;
      closeAll();
      say(idle);
      return;
    }
    // 16 kHz is what the camera takes, so the browser resamples the
    // microphone into it here. A browser that will not connect a
    // microphone to a context at another rate than its own (Firefox has
    // said "different sample-rate is currently not supported") gets one at
    // the microphone's rate instead, and reostream resamples; the rate goes
    // to reostream with the socket. Firefox 161 takes 16 kHz (12-04).
    var AC = window.AudioContext || window.webkitAudioContext;
    var refused = '';
    try {
      ctx = new AC({ sampleRate: 16000 });
      src = ctx.createMediaStreamSource(stream);
    } catch (err) {
      refused = err.message;
      if (ctx) { ctx.close(); ctx = null; }
      try {
        ctx = new AC();
        src = ctx.createMediaStreamSource(stream);
      } catch (err2) {
        closeAll();
        say('microphone could not be used: ' + err2.message);
        report('microphone could not be used: ' + err2.message);
        return;
      }
    }
    muteLive();
    playAt = 0;
    var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    ws = new WebSocket(proto + '//' + location.host + pageBase + '/cameras/' +
      encodeURIComponent(btn.dataset.camera) + '/talk?rate=' + Math.round(ctx.sampleRate));
    ws.binaryType = 'arraybuffer';
    // For reostream's log: how the microphone was set up here.
    ws.onopen = function () {
      var t = stream.getAudioTracks()[0], st = t && t.getSettings ? t.getSettings() : {};
      ws.send('microphone ' + (st.sampleRate || '?') + ' Hz, audio context ' + ctx.sampleRate + ' Hz' +
        (refused ? ' (16 kHz refused: ' + refused + ')' : '') + ', ' + navigator.userAgent);
    };
    ws.onmessage = function (m) {
      if (typeof m.data === 'string') {
        if (held || m.data.indexOf('talking') !== 0) say(m.data);
      } else {
        play(m.data);
      }
    };
    ws.onclose = function () {
      if (!ws) return;
      closeAll();
      say('the camera connection closed');
      // Firefox closes the socket as the page is being left, before
      // pagehide runs; that is not a problem worth logging.
      if (!leaving) report('the talk connection closed while the page was open');
    };
    opening = false;

    proc = ctx.createScriptProcessor(1024, 1, 1);
    proc.onaudioprocess = function (ev) {
      // Only while the button is held: between presses the session stays
      // open, but nothing is said.
      if (!held || !ws || ws.readyState !== 1) return;
      frames++;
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
    stream.getAudioTracks().forEach(function (t) {
      t.addEventListener('ended', function () { report('the microphone stopped (' + (t.label || 'no name') + ')'); });
      t.addEventListener('mute', function () { report('the microphone went silent: the system muted it (' + (t.label || 'no name') + ')'); });
    });
  }

  // Held for a few seconds with not one block of sound from the
  // microphone: the page would otherwise say "talking" and send nothing.
  function watch() {
    var before = frames;
    setTimeout(function () {
      if (held && ws && frames === before) {
        say("the microphone is sending nothing; check the system's input device");
        report('Talk held 3 s and the microphone sent nothing (audio context ' + (ctx ? ctx.state + ', ' + ctx.sampleRate + ' Hz' : 'none') + ')');
      }
    }, 3000);
  }

  async function start(e) {
    e.preventDefault();
    if (held) return;
    held = true;
    btn.classList.add('talking');
    if (ws && ws.readyState === 1) {
      say('talking, release to stop');
      watch();
      return;
    }
    if (!opening) await open();
    if (ws) watch();
  }

  function release() {
    if (!held) return;
    held = false;
    btn.classList.remove('talking');
    if (!ws) { closeAll(); say(idle); return; }
    say('listening; press to talk');
  }
  var leaving = false;
  window.addEventListener('beforeunload', function () { leaving = true; });
  function leave() { if (ws || opening) { closeAll(); say(idle); } }
  document.addEventListener('visibilitychange', function () { if (document.hidden) leave(); });
  window.addEventListener('pagehide', leave);
  btn.addEventListener('pointerdown', start);
  btn.addEventListener('pointerup', release);
  btn.addEventListener('pointerleave', release);
  btn.addEventListener('pointercancel', release);
  btn.addEventListener('contextmenu', function (e) { e.preventDefault(); });

  // The talk recording being saved, if any (talkrec.go): how long it has run
  // and, once the talker stops, how long until it ends and is listed in
  // Recordings. Stop saves it now. Asked every second while talk is open or
  // a recording runs, else every 5 s, so one started from another page shows.
  var recBox = document.getElementById('talk-rec');
  if (recBox) {
    var recText = document.getElementById('talk-rec-text'), recStop = document.getElementById('talk-rec-stop');
    var recUrl = pageBase + '/cameras/' + encodeURIComponent(btn.dataset.camera) + '/talk/recording';
    var recOn = false;
    var mmss = function (s) { s = Math.floor(s); return Math.floor(s / 60) + ':' + ('0' + s % 60).slice(-2); };
    var recPoll = function () {
      if (document.hidden) return Promise.resolve();
      return fetch(recUrl, {credentials: 'same-origin', cache: 'no-store'})
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (st) {
          if (!st) return;
          recOn = st.on;
          recBox.hidden = !st.on;
          if (!st.on) return;
          var t = 'Recording ' + mmss(st.seconds);
          if (st.left < st.tail - 1) t += ', saved in ' + Math.ceil(st.left) + ' s';
          recText.textContent = t;
        })
        .catch(function () {});
    };
    var recLoop = function () {
      recPoll().then(function () { setTimeout(recLoop, (ws || recOn) ? 1000 : 5000); });
    };
    recLoop();
    recStop.addEventListener('click', function () {
      recStop.disabled = true;
      fetch(recUrl + '/stop', {method: 'POST', credentials: 'same-origin'})
        .catch(function () {})
        .then(function () { recStop.disabled = false; return recPoll(); });
    });
  }
})();
