// Custom siren sound (camera.html "sound"), the sound on detection clip
// ("soundfollow") and quick replies: a chosen file, or a recording made here
// from the microphone, is mixed to mono, resampled to 16 kHz and cut to
// data-max seconds (10 for the siren) in the browser, and the 16-bit samples
// posted to data-upload; the server encodes and uploads or keeps them.
(function () {
  // The prefix the page is served under: "" at the root, or a proxy's or
  // Home Assistant ingress's path. layout.html puts it in a meta tag.
  var pageBase = (document.querySelector('meta[name="reostream-base"]') || {}).content || '';
  document.querySelectorAll('section.sound').forEach(function (sec) {
    var cam = sec.dataset.camera;
    var file = sec.querySelector('.sound-file');
    var up = sec.querySelector('.sound-upload');
    var test = sec.querySelector('.sound-test');
    var msg = sec.querySelector('.sound-msg');
    var max = Number(sec.dataset.max) || 5;
    var upPath = sec.dataset.upload || 'sound';
    var testPath = sec.dataset.test || 'sound/test';
    var ask = sec.dataset.confirm || 'Play the siren sound out loud on the camera?';
    function say(t) { msg.textContent = t; }
    var nameBox = sec.querySelector('.sound-name');
    var recBtn = sec.querySelector('.sound-rec');
    var listen = sec.querySelector('.sound-listen');
    // recorded is the last recording, an AudioBuffer; a file chosen after
    // it replaces it, as a new recording replaces the file.
    var recorded = null;
    // With a recording or a file waiting, Play on camera plays that one
    // (over talk, nothing saved), so it can be heard from the camera before
    // Upload replaces anything. With none, it plays what the camera has.
    var testLabel = test ? test.textContent : '';
    function pending() { return !!(recorded || file.files.length); }
    function ready() {
      up.disabled = !pending();
      if (test) test.textContent = pending() ? 'Play this one on camera' : testLabel;
    }
    file.addEventListener('change', function () {
      recorded = null;
      if (listen) listen.hidden = true;
      ready();
    });

    // 16 kHz mono 16-bit, cut to max seconds: what every upload here takes.
    function toPCM(audio) {
      var secs = Math.min(audio.duration, max);
      var off = new OfflineAudioContext(1, Math.max(1, Math.ceil(secs * 16000)), 16000);
      var src = off.createBufferSource();
      src.buffer = audio;
      src.connect(off.destination);
      src.start(0);
      return off.startRendering().then(function (rendered) {
        var f32 = rendered.getChannelData(0);
        var pcm = new Int16Array(f32.length);
        for (var i = 0; i < f32.length; i++) {
          var v = Math.max(-1, Math.min(1, f32[i]));
          pcm[i] = v < 0 ? v * 32768 : v * 32767;
        }
        return pcm;
      });
    }

    up.addEventListener('click', function () {
      var f = file.files[0];
      if (!recorded && !f) return;
      if (nameBox && !nameBox.value.trim()) { say('Give the reply a name first.'); return; }
      up.disabled = true;
      say('Preparing the sound...');
      var audio = recorded ? Promise.resolve(recorded) : f.arrayBuffer().then(function (buf) {
        var AC = window.AudioContext || window.webkitAudioContext;
        return new AC().decodeAudioData(buf);
      });
      audio.then(toPCM).then(function (pcm) {
        say(sec.dataset.upload ? 'Saving...' : 'Uploading to the camera...');
        return fetch(pageBase + '/cameras/' + encodeURIComponent(cam) + '/' + upPath + (nameBox ? '?reply=' + encodeURIComponent(nameBox.value.trim()) : ''), {
          method: 'POST', headers: { 'Content-Type': 'application/octet-stream' }, body: pcm.buffer
        });
      }).then(function (r) { return r.json(); }).then(function (j) {
        say(j.ok ? 'Done: ' + j.detail + '.' : 'Not saved: ' + j.detail);
        // Saved: Play on camera goes back to playing what the camera has.
        if (j.ok) { recorded = null; file.value = ''; if (listen) listen.hidden = true; }
        if (j.ok && nameBox) location.reload();
      }).catch(function (e) {
        say('Could not read that as audio (' + e + ').');
      }).then(ready);
    });

    // Record: the microphone, collected as it comes and stopped by the
    // button or at max seconds. Browsers give the microphone only to a page
    // on https or localhost, so on plain http the button stays hidden.
    if (recBtn && navigator.mediaDevices && navigator.mediaDevices.getUserMedia) {
      recBtn.hidden = false;
      var rec = null;
      function stop() {
        if (!rec) return;
        var r = rec;
        rec = null;
        clearInterval(r.tick);
        r.proc.disconnect();
        r.src.disconnect();
        r.stream.getTracks().forEach(function (t) { t.stop(); });
        var n = r.chunks.reduce(function (a, c) { return a + c.length; }, 0);
        recBtn.textContent = 'Record';
        if (!n) { r.ctx.close(); say('Nothing was recorded.'); return; }
        var buf = r.ctx.createBuffer(1, n, r.ctx.sampleRate);
        var data = buf.getChannelData(0), at = 0;
        r.chunks.forEach(function (c) { data.set(c, at); at += c.length; });
        r.ctx.close();
        recorded = buf;
        file.value = '';
        if (listen) listen.hidden = false;
        ready();
        say('Recorded ' + buf.duration.toFixed(1) + ' s. Listen, then ' + (nameBox ? 'Add' : 'Upload') + ' to keep it.');
      }
      recBtn.addEventListener('click', function () {
        if (rec) { stop(); return; }
        navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } }).then(function (stream) {
          var AC = window.AudioContext || window.webkitAudioContext;
          var ctx = new AC();
          var src = ctx.createMediaStreamSource(stream);
          var proc = ctx.createScriptProcessor(4096, 1, 1);
          var r = { ctx: ctx, src: src, proc: proc, stream: stream, chunks: [], started: Date.now() };
          proc.onaudioprocess = function (e) {
            if (rec === r) r.chunks.push(new Float32Array(e.inputBuffer.getChannelData(0)));
          };
          src.connect(proc);
          proc.connect(ctx.destination); // a processor not connected is never run
          rec = r;
          recBtn.textContent = 'Stop';
          r.tick = setInterval(function () {
            var secs = (Date.now() - r.started) / 1000;
            say('Recording ' + secs.toFixed(0) + ' of ' + max + ' s...');
            if (secs >= max) stop();
          }, 250);
          say('Recording 0 of ' + max + ' s...');
        }).catch(function (e) { say('Microphone refused: ' + e.message); });
      });
      if (listen) listen.addEventListener('click', function () {
        if (!recorded) return;
        var AC = window.AudioContext || window.webkitAudioContext;
        var ctx = new AC();
        var src = ctx.createBufferSource();
        src.buffer = recorded;
        src.connect(ctx.destination);
        src.onended = function () { ctx.close(); };
        src.start(0);
      });
    }
    function chosen() {
      if (recorded) return Promise.resolve(recorded);
      return file.files[0].arrayBuffer().then(function (buf) {
        var AC = window.AudioContext || window.webkitAudioContext;
        return new AC().decodeAudioData(buf);
      });
    }
    if (test) test.addEventListener('click', function () {
      if (pending()) {
        if (!confirm('Play this sound out loud on the camera? It is not saved, and the ' + (sec.dataset.upload ? 'saved clip' : 'siren') + ' stays as it is.')) return;
        say('Playing on the camera...');
        chosen().then(toPCM).then(function (pcm) {
          return fetch(pageBase + '/cameras/' + encodeURIComponent(cam) + '/sound/preview', {
            method: 'POST', headers: { 'Content-Type': 'application/octet-stream' }, body: pcm.buffer
          });
        }).then(function (r) { return r.json(); }).then(function (j) {
          say(j.ok ? 'Played on the camera, at the talk volume. Not saved: Upload to keep it.' : 'Could not play: ' + j.detail);
        }).catch(function (e) { say('Could not play (' + e + ').'); });
        return;
      }
      if (!confirm(ask)) return;
      fetch(pageBase + '/cameras/' + encodeURIComponent(cam) + '/' + testPath, { method: 'POST' })
        .then(function (r) { return r.json(); })
        .then(function (j) { say(j.ok ? (sec.dataset.test ? 'Played on the camera.' : 'Playing on the camera.') : 'Could not play: ' + j.detail); });
    });
  });
  // Quick replies: a press plays the named clip at once, no question asked;
  // the button is the whole point of a quick reply.
  document.querySelectorAll('.replies').forEach(function (box) {
    var cam = box.dataset.camera;
    var msg = box.querySelector('.reply-msg');
    box.querySelectorAll('.reply-play').forEach(function (b) {
      b.addEventListener('click', function () {
        b.disabled = true;
        if (msg) msg.textContent = 'Playing ' + b.dataset.reply + '...';
        fetch(pageBase + '/cameras/' + encodeURIComponent(cam) + '/replies/play?reply=' + encodeURIComponent(b.dataset.reply), { method: 'POST' })
          .then(function (r) { return r.json(); })
          .then(function (j) { if (msg) msg.textContent = j.ok ? 'Played ' + b.dataset.reply + '.' : 'Not played: ' + j.detail; })
          .catch(function (e) { if (msg) msg.textContent = 'Not played (' + e + ').'; })
          .then(function () { b.disabled = false; });
      });
    });
  });
})();
