// Talk on the camera page. Talk opens a session: the camera's own sound,
// echo removed, comes back over a WebSocket, and the microphone goes to the
// camera's speaker as 16 bit PCM while Push to talk is held. End, or leaving
// the page, closes it. Starting and ending it are deliberate so a talk
// recording (talkrec.go) is exactly one session, saved when it ends.
(function () {
  // The prefix the page is served under: "" at the root, or a proxy's or
  // Home Assistant ingress's path. layout.html puts it in a meta tag.
  var pageBase = (document.querySelector('meta[name="reostream-base"]') || {}).content || '';
  var btn = document.getElementById('talk-button');
  if (!btn) return;
  var status = document.getElementById('talk-status');
  var startBtn = document.getElementById('talk-start');
  var endBtn = document.getElementById('talk-end');
  var label = document.getElementById('talk-push-label');
  var idle = '', ready = '';
  // The card shows Talk alone until a session is open, then Push to talk
  // and End.
  // With Save talk on, the timer's place is kept from the start of the
  // session, so Push to talk does not shrink when the first reading comes.
  var records = btn.closest('.talk-card').dataset.record === '1';
  // On the Intercom page the button talks to every ticked camera through
  // /intercom/talk; nothing comes back and nothing is recorded.
  var intercom = btn.dataset.intercom === '1';
  function talkPath(rate) {
    if (!intercom) return '/cameras/' + encodeURIComponent(btn.dataset.camera) + '/talk?rate=' + rate;
    var cams = [];
    document.querySelectorAll('input[name="intercom-cam"]:checked').forEach(function (b) { cams.push(b.value); });
    return cams.length ? '/intercom/talk?cams=' + encodeURIComponent(cams.join(',')) + '&rate=' + rate : '';
  }
  var recKick = function () {};
  function showSession(on) {
    startBtn.hidden = on;
    btn.hidden = !on;
    endBtn.hidden = !on;
    var box = document.getElementById('talk-rec');
    if (box && records) {
      box.hidden = !on;
      if (on) document.getElementById('talk-rec-text').textContent = '0:00';
    }
    if (on) recKick();
    startBtn.disabled = false;
  }
  // The card is its buttons; a line under them only says what went wrong.
  function say(t) { status.textContent = t; status.hidden = !t; }
  // What went wrong here also goes to reostream's log, under the camera,
  // so a problem report needs the log and not the browser's console (#55).
  function report(msg) {
    if (intercom) return;
    try {
      fetch(pageBase + '/cameras/' + encodeURIComponent(btn.dataset.camera) + '/talk/report',
        {method: 'POST', body: new URLSearchParams({m: msg + ' (' + navigator.userAgent + ')'})}).catch(function () {});
    } catch (e) {}
  }

  if (!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia)) {
    startBtn.disabled = true;
    say('The mic needs https or localhost: open http://localhost:8562 over an SSH tunnel, ' +
        'or allow this address at chrome://flags/#unsafely-treat-insecure-origin-as-secure.');
    return;
  }

  var ws = null, ctx = null, src = null, proc = null, stream = null, held = false;
  var opening = false, playAt = 0, frames = 0, ended = '';

  // The session stays open between presses, so pressing again is instant:
  // a new one costs a login to the camera, and the camera pauses its own
  // sound each time one opens and closes. It also closes when the page is
  // hidden, because a camera takes one talk session at a time, and a tab
  // left open would otherwise keep Frigate and the Home app from talking
  // through it.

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
    label.textContent = 'Push to talk';
    if (proc) { proc.disconnect(); proc = null; }
    if (src) { src.disconnect(); src = null; }
    if (stream) { stream.getTracks().forEach(function (t) { t.stop(); }); stream = null; }
    if (ws) { var w = ws; ws = null; w.close(); }
    if (ctx) { ctx.close(); ctx = null; }
    unmuteLive();
    showSession(false);
  }

  async function open() {
    opening = true;
    ended = '';
    startBtn.disabled = true;
    say('Connecting');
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
      say('Mic refused: ' + err.message);
      report('microphone refused: ' + err.message);
      return;
    }
    if (!opening) {
      // Ended, or the page hidden, while the browser was still asking for
      // the microphone.
      closeAll();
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
        say('Mic not usable: ' + err2.message);
        report('microphone could not be used: ' + err2.message);
        return;
      }
    }
    muteLive();
    playAt = 0;
    var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    var path = talkPath(Math.round(ctx.sampleRate));
    if (!path) {
      closeAll();
      say('Tick at least one camera.');
      return;
    }
    ws = new WebSocket(proto + '//' + location.host + pageBase + path);
    ws.binaryType = 'arraybuffer';
    // For reostream's log: how the microphone was set up here.
    ws.onopen = function () {
      var t = stream.getAudioTracks()[0], st = t && t.getSettings ? t.getSettings() : {};
      ws.send('microphone ' + (st.sampleRate || '?') + ' Hz, audio context ' + ctx.sampleRate + ' Hz' +
        (refused ? ' (16 kHz refused: ' + refused + ')' : '') + ', ' + navigator.userAgent);
    };
    ws.onmessage = function (m) {
      if (typeof m.data === 'string') {
        if (m.data === 'connected') {
          showSession(true);
          say(ready);
        } else if (m.data.indexOf('ended: ') === 0) {
          ended = m.data.slice(7);
        } else {
          // Before the session is up this is why it could not start, which
          // stays on the card once the connection closes.
          if (btn.hidden) ended = m.data;
          say(m.data);
        }
      } else {
        play(m.data);
      }
    };
    ws.onclose = function () {
      if (!ws) return;
      closeAll();
      if (ended) { say(ended); return; }
      say('Talk disconnected');
      // Firefox closes the socket as the page is being left, before
      // pagehide runs; that is not a problem worth logging.
      if (!leaving) report('the talk connection closed while the page was open');
    };
    opening = false;

    proc = ctx.createScriptProcessor(1024, 1, 1);
    proc.onaudioprocess = function (ev) {
      // Only while Push to talk is held: between presses the session stays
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
        say('No sound from the mic. Check the input device.');
        report('Talk held 3 s and the microphone sent nothing (audio context ' + (ctx ? ctx.state + ', ' + ctx.sampleRate + ' Hz' : 'none') + ')');
      }
    }, 3000);
  }

  function start(e) {
    e.preventDefault();
    if (held || !ws || ws.readyState !== 1) return;
    held = true;
    btn.classList.add('talking');
    label.textContent = 'Talking';
    watch();
  }

  function release() {
    if (!held) return;
    held = false;
    btn.classList.remove('talking');
    label.textContent = 'Push to talk';
  }

  startBtn.addEventListener('click', function () {
    if (!ws && !opening) open();
  });
  endBtn.addEventListener('click', function () {
    if (ws || opening) { closeAll(); say(idle); }
  });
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

  // The talk recording being saved, if any (talkrec.go): how long it has
  // run. It is saved and listed in Recordings when the session ends. Asked
  // every second while talk is open or a recording runs, else every 5 s, so
  // one started from another page shows.
  var recBox = document.getElementById('talk-rec');
  if (recBox) {
    var recText = document.getElementById('talk-rec-text');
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
          recBox.hidden = !st.on && !(ws && records);
          if (!st.on) return;
          recText.textContent = mmss(st.seconds);
        })
        .catch(function () {});
    };
    var recTimer = null;
    var recLoop = function () {
      clearTimeout(recTimer);
      recPoll().then(function () {
        clearTimeout(recTimer);
        recTimer = setTimeout(recLoop, (ws || recOn) ? 1000 : 5000);
      });
    };
    recLoop();
    // The session just opened: read it now and every second from here,
    // rather than at the end of a 5 s wait.
    recKick = recLoop;
  }
})();
