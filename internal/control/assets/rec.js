// Recordings: play a clip off the camera's card. The camera sends the
// range as it reads it, so a clip starts within a few seconds and plays as
// it arrives.
(function () {
  'use strict';
  // The prefix the page is served under: "" at the root, or a proxy's or
  // Home Assistant ingress's path. layout.html puts it in a meta tag.
  var pageBase = (document.querySelector('meta[name="reostream-base"]') || {}).content || '';
  var box = document.getElementById('rec-player');
  if (!box) return;
  var video = box.querySelector('video'), empty = document.getElementById('rec-empty');
  var now = document.getElementById('rec-now'), dl = document.getElementById('rec-dl');
  var clips = Array.prototype.slice.call(document.querySelectorAll('.rec-clip'));
  var spans = document.querySelectorAll('.rec-span');
  var base = pageBase + '/cameras/' + encodeURIComponent(box.dataset.camera) + '/recordings/clip';
  var stream = 'sub', cur = -1, player = null;
  // A clip's sound can start a moment before its first picture, so what can
  // play starts a little after 0. Chrome skips that gap; Firefox (ESR 140)
  // sat silent at 0:00, on first play and after dragging back to the start
  // (#55). Only a gap at the very start is skipped, so an ordinary seek
  // that mpegts.js is still loading is left alone.
  function skipLeadingGap() {
    if (!video.buffered.length) return;
    var first = video.buffered.start(0);
    if (video.currentTime < first && first < 2) video.currentTime = first;
  }
  ['canplay', 'seeking', 'waiting'].forEach(function (e) { video.addEventListener(e, skipLeadingGap); });
  // Turned like the live player (#15): every clip when the camera has a
  // rotate setting, else a clip whose picture is tall, from a camera that
  // sends its full resolution sideways. See recPage.Rotate.
  var rotate = +box.dataset.rotate || 0, rotateSet = box.dataset.rotateSet === '1';
  if (window.reostreamTurn) {
    reostreamTurn(box, video, rotateSet ? rotate : 0);
    video.addEventListener('loadedmetadata', function () {
      reostreamTurn(box, video, rotateSet || video.videoHeight > video.videoWidth ? rotate : 0);
    });
  }
  try { stream = localStorage.getItem('reostream.recStream') || 'sub'; } catch (e) {}

  function stop() {
    if (!player) return;
    try { player.pause(); player.unload(); player.detachMediaElement(); player.destroy(); } catch (e) {}
    player = null;
  }
  function url(c, download) {
    if (c.dataset.saved) return base.replace(/\/clip$/, '/saved') + '?f=' + encodeURIComponent(c.dataset.saved) + (download ? '&download=1' : '');
    // A talk recording is MPEG-TS on disk, so it plays through mpegts.js
    // like a clip off the card, from its own file (talkrec.go).
    if (c.dataset.talk) return base.replace(/\/clip$/, '/talk') + '?f=' + encodeURIComponent(c.dataset.talk) + (download ? '&download=1' : '');
    return base + '?start=' + c.dataset.start + '&end=' + c.dataset.end + '&stream=' + stream +
      '&audio=' + c.dataset.audio + (download ? '&download=1' : '');
  }
  function play(i) {
    if (i < 0 || i >= clips.length) return;
    cur = i;
    var c = clips[i];
    clips.forEach(function (x, j) { x.setAttribute('aria-current', j === i ? 'true' : 'false'); });
    spans.forEach(function (x) { x.classList.toggle('current', +x.dataset.i === i); });
    c.scrollIntoView({block: 'nearest'});
    now.textContent = c.dataset.start.replace('T', ' ') + ' → ' + c.dataset.end.slice(11);
    dl.href = url(c, true); dl.hidden = false;
    del.hidden = !c.dataset.talk; confirmBox.hidden = true;
    stop();
    if (c.dataset.saved) {
      // Saved here: a plain file the browser plays and seeks on its own.
      video.src = url(c, false);
      video.hidden = false;
      empty.hidden = true;
      if (window.reostreamAudio) reostreamAudio.play(video); else video.play().catch(function () {});
      return;
    }
    video.removeAttribute('src');
    empty.textContent = 'Loading from the camera…'; empty.hidden = false;
    if (!window.mpegts || !mpegts.isSupported()) { empty.textContent = 'This browser cannot play the clip; use Download.'; return; }
    player = mpegts.createPlayer({type: 'mpegts', isLive: false, url: url(c, false)}, {enableStashBuffer: true});
    player.attachMediaElement(video);
    // A browser that cannot decode the clip (main is often H.265, which
    // Chrome on Linux and Firefox lack) says so here instead of loading
    // forever.
    var mine = player;
    player.on(mpegts.Events.ERROR, function () {
      if (player !== mine) return;
      empty.textContent = 'This browser cannot play this clip' + (stream === 'main' ? ' in main quality; try Sub, or' : ';') + ' use Download.';
      empty.hidden = false;
    });
    player.load();
    video.hidden = false;
    video.addEventListener('playing', function once() { video.removeEventListener('playing', once); empty.hidden = true; });
    if (window.reostreamAudio) reostreamAudio.play(video); else video.play().catch(function () {});
  }
  // Talk recordings are reostream's own files, so they can be deleted
  // here (#55); clips on the camera's card are the camera's business.
  var del = document.getElementById('rec-del'), confirmBox = document.getElementById('rec-confirm');
  function remove(form) {
    fetch(base.replace(/\/clip$/, '/talk/delete'), {method: 'POST', body: new URLSearchParams(form)})
      .then(function (r) { return r.ok ? location.reload() : r.text().then(function (t) { throw new Error(t); }); })
      .catch(function (err) { confirmBox.hidden = true; now.textContent = 'Could not delete: ' + err.message; });
  }
  if (del) {
    del.addEventListener('click', function () { confirmBox.hidden = false; del.hidden = true; });
    document.getElementById('rec-del-no').addEventListener('click', function () { confirmBox.hidden = true; del.hidden = false; });
    document.getElementById('rec-del-one').addEventListener('click', function () {
      if (cur >= 0 && clips[cur].dataset.talk) { stop(); remove({f: clips[cur].dataset.talk}); }
    });
    document.getElementById('rec-del-all').addEventListener('click', function () { stop(); remove({all: '1'}); });
  }
  clips.forEach(function (c, i) { c.addEventListener('click', function () { play(i); }); });
  spans.forEach(function (s) { s.addEventListener('click', function () { play(+s.dataset.i); }); });
  function step(d) {
    for (var i = cur + d; i >= 0 && i < clips.length; i += d) {
      if (!clips[i].parentNode.hidden) { play(i); return; }
    }
  }
  // Playback speed (#61), the browser's own rate, so nothing is re-encoded.
  // Loading a clip resets playbackRate to defaultPlaybackRate, so both are
  // set, which keeps the speed from one clip to the next. A clip read from
  // the camera only arrives as fast as the camera sends it, so at the top
  // speeds it pauses to load; a saved one does not.
  var speedOpts = Array.prototype.slice.call(document.querySelectorAll('.rec-speed .seg-opt'));
  var rates = speedOpts.map(function (o) { return +o.dataset.rate; });
  var speed = 1;
  function setSpeed(r) {
    speed = r;
    video.defaultPlaybackRate = r;
    video.playbackRate = r;
    speedOpts.forEach(function (o) { o.setAttribute('aria-checked', +o.dataset.rate === r ? 'true' : 'false'); });
  }
  speedOpts.forEach(function (o) { o.addEventListener('click', function () { setSpeed(+o.dataset.rate); }); });
  video.addEventListener('loadedmetadata', function () { if (video.playbackRate !== speed) video.playbackRate = speed; });
  function stepSpeed(d) {
    var i = rates.indexOf(speed) + d;
    if (i >= 0 && i < rates.length) setSpeed(rates[i]);
  }

  document.getElementById('rec-prev').addEventListener('click', function () { step(-1); });
  document.getElementById('rec-next').addEventListener('click', function () { step(1); });
  video.addEventListener('ended', function () { step(1); });

  document.querySelectorAll('.rec-stream .seg-opt').forEach(function (b) {
    b.setAttribute('aria-checked', b.dataset.stream === stream ? 'true' : 'false');
    b.addEventListener('click', function () {
      stream = b.dataset.stream;
      try { localStorage.setItem('reostream.recStream', stream); } catch (e) {}
      document.querySelectorAll('.rec-stream .seg-opt').forEach(function (o) { o.setAttribute('aria-checked', o === b ? 'true' : 'false'); });
      if (cur >= 0) play(cur);
    });
  });
  // Type filters hide clips from the list and the bar.
  document.querySelectorAll('.kind-chip').forEach(function (chip) {
    chip.addEventListener('click', function () {
      var on = chip.getAttribute('aria-pressed') !== 'true';
      chip.setAttribute('aria-pressed', on ? 'true' : 'false');
      clips.forEach(function (c) { if (c.dataset.kind === chip.dataset.kind) c.parentNode.hidden = !on; });
      spans.forEach(function (s) { if (clips[+s.dataset.i].dataset.kind === chip.dataset.kind) s.hidden = !on; });
    });
  });
  document.addEventListener('keydown', function (e) {
    var t = e.target && e.target.tagName;
    if (t === 'INPUT' || t === 'TEXTAREA') return;
    if (e.key === 'ArrowRight' && e.altKey) step(1);
    if (e.key === 'ArrowLeft' && e.altKey) step(-1);
    if (e.key === '>') stepSpeed(1);
    if (e.key === '<') stepSpeed(-1);
  });
})();
