// Custom siren sound (camera.html "sound") and the sound on detection clip
// ("soundfollow"): decode the chosen file in the browser, mix to mono,
// resample to 16 kHz, cut to data-max seconds (5, the siren's), and post the
// 16-bit samples to data-upload; the server encodes and uploads or keeps
// them.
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
    file.addEventListener('change', function () { up.disabled = !file.files.length; });
    up.addEventListener('click', function () {
      var f = file.files[0];
      if (!f) return;
      if (nameBox && !nameBox.value.trim()) { say('Give the reply a name first.'); return; }
      up.disabled = true;
      say('Preparing the sound...');
      f.arrayBuffer().then(function (buf) {
        var AC = window.AudioContext || window.webkitAudioContext;
        return new AC().decodeAudioData(buf);
      }).then(function (audio) {
        var secs = Math.min(audio.duration, max);
        var off = new OfflineAudioContext(1, Math.ceil(secs * 16000), 16000);
        var src = off.createBufferSource();
        src.buffer = audio;
        src.connect(off.destination);
        src.start(0);
        return off.startRendering();
      }).then(function (rendered) {
        var f32 = rendered.getChannelData(0);
        var pcm = new Int16Array(f32.length);
        for (var i = 0; i < f32.length; i++) {
          var v = Math.max(-1, Math.min(1, f32[i]));
          pcm[i] = v < 0 ? v * 32768 : v * 32767;
        }
        say(sec.dataset.upload ? 'Saving...' : 'Uploading to the camera...');
        return fetch(pageBase + '/cameras/' + encodeURIComponent(cam) + '/' + upPath + (nameBox ? '?reply=' + encodeURIComponent(nameBox.value.trim()) : ''), {
          method: 'POST', headers: { 'Content-Type': 'application/octet-stream' }, body: pcm.buffer
        });
      }).then(function (r) { return r.json(); }).then(function (j) {
        say(j.ok ? 'Done: ' + j.detail + '.' : 'Not saved: ' + j.detail);
        if (j.ok && nameBox) location.reload();
      }).catch(function (e) {
        say('Could not read that file as audio (' + e + ').');
      }).then(function () { up.disabled = !file.files.length; });
    });
    if (test) test.addEventListener('click', function () {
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
