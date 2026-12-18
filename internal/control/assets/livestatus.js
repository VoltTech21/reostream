// Keeps each camera's health current on whatever page is open: the
// sidebar's dots, the Fleet cards' badges and stream numbers, and the
// camera page's badge. They used to show the state as of the page's load,
// so a camera that dropped still read healthy until a refresh. reostream
// answers from memory (livestatus.go); no camera is contacted.
(function () {
  'use strict';
  var pageBase = (document.querySelector('meta[name="reostream-base"]') || {}).content || '';

  function setState(el, state) {
    if (!el) return;
    el.className = el.className.split(' ').filter(function (c) { return c.indexOf('state-') !== 0; }).join(' ') + ' state-' + state;
  }
  // The camera's name is compared, not put into a selector, so no name
  // can break one.
  function byCamera(sel, key, name) {
    var out = [];
    document.querySelectorAll(sel).forEach(function (el) { if (el.dataset[key] === name) out.push(el); });
    return out;
  }

  function apply(cams) {
    cams.forEach(function (c) {
      byCamera('.sidebar a[data-rail]', 'rail', c.name).forEach(function (a) { setState(a.querySelector('.dot'), c.state); });
      byCamera('.statebadge[data-badge]', 'badge', c.name).forEach(function (b) {
        setState(b, c.state);
        var l = b.querySelector('.statebadge-label');
        if (l) l.textContent = c.label;
      });
      byCamera('.camcard[data-camera]', 'camera', c.name).forEach(function (card) {
        var badge = card.querySelector('.tile-state');
        setState(badge, c.state);
        var l = card.querySelector('.tile-state-label');
        if (l) l.textContent = c.label;
        setState(card.querySelector('.tile-name .dot'), c.state);
        c.streams.forEach(function (st) {
          card.querySelectorAll('.streamline').forEach(function (line) {
            if (line.dataset.stream !== st.stream) return;
            setState(line.querySelector('.stream-name .dot'), st.state);
            var fps = line.querySelector('.s-fps'), mb = line.querySelector('.s-mb'), rs = line.querySelector('.s-restarts');
            if (fps) fps.textContent = st.fps.toFixed(1) + ' fps';
            if (mb) mb.textContent = st.mb + ' Mb';
            if (rs) {
              rs.hidden = !st.error;
              rs.textContent = st.restarts + ' restarts ⓘ';
              if (st.error) rs.title = 'last error: ' + st.error;
            }
          });
        });
      });
    });
  }

  function tick() {
    if (document.hidden) return;
    fetch(pageBase + '/status/live', {credentials: 'same-origin'})
      .then(function (r) {
        if (r.status === 401 && r.headers.get('X-Signed-Out')) signedOut();
        return r.ok ? r.json() : null;
      })
      .then(function (cams) { if (cams) apply(cams); })
      .catch(function () {});
  }
  // Signed out while the page was open (the session ended, or another tab
  // signed out): every control on it would now be refused, so say so over
  // the page instead of letting it look usable.
  function signedOut() {
    if (document.getElementById('signed-out')) return;
    var bar = document.createElement('div');
    bar.id = 'signed-out';
    bar.className = 'signed-out';
    bar.setAttribute('role', 'alert');
    bar.innerHTML = '<span>Signed out. Changes on this page will not be saved.</span> <a></a>';
    var a = bar.querySelector('a');
    a.textContent = 'Sign in again';
    a.href = pageBase + '/login';
    document.body.appendChild(bar);
    document.body.classList.add('is-signed-out');
  }
  window.reostreamSignedOut = signedOut;
  setInterval(tick, 5000);
  document.addEventListener('visibilitychange', function () { if (!document.hidden) tick(); });
})();
