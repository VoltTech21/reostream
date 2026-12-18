// Weekly schedule grids (camera.html "schedule"): 7 days x 24 hours, one
// cell per slot, slot = day*24 + hour as the camera stores it. Tap a cell to
// flip it; drag to paint the value the first cell took. Save posts the one
// table the selected tab names.
(function () {
  var DAYS = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
  document.querySelectorAll('section.sched').forEach(function (sec) {
    var form = sec.querySelector('form');
    var grid = sec.querySelector('.sched-grid');
    var save = sec.querySelector('.sched-save');
    var tabs = Array.prototype.slice.call(sec.querySelectorAll('.sched-tab'));
    var cur = null, table = [], dirty = false, painting = null;

    function cell(i) { return grid.querySelector('[data-slot="' + i + '"]'); }
    function draw() {
      for (var i = 0; i < table.length; i++) {
        var c = cell(i);
        if (c) c.setAttribute('aria-pressed', table[i] === '1' ? 'true' : 'false');
      }
      form.table.value = table.join('');
      save.disabled = !dirty;
    }
    // Wide: a row per day and a column per hour, so the week fills a wide
    // section instead of a 470 px strip 24 rows tall. Narrow (a phone):
    // hours down, days across, as before. The slot numbers are the same
    // either way; only where each cell sits changes.
    var WIDE_PX = 640;
    var wide = null;
    // The form, not the grid: the narrow grid is capped at 32rem itself.
    function isWide() { return grid.parentNode.clientWidth >= WIDE_PX; }
    function addCell(d, hr) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'sched-cell';
      b.dataset.slot = d * 24 + hr;
      b.setAttribute('aria-label', (DAYS[d] || 'Day ' + (d + 1)) + ' ' + hr + ':00');
      grid.appendChild(b);
    }
    function label(cls, text) {
      var l = document.createElement('span');
      l.className = cls;
      l.textContent = text;
      grid.appendChild(l);
    }
    function two(n) { return (n < 10 ? '0' : '') + n; }
    function build(slots) {
      grid.innerHTML = '';
      var days = Math.round(slots / 24) || 7;
      wide = isWide();
      grid.classList.toggle('wide', wide);
      if (wide) {
        grid.style.gridTemplateColumns = '2.5rem repeat(24, minmax(0, 1fr))';
        grid.appendChild(document.createElement('span'));
        for (var h = 0; h < 24; h++) label('sched-hour', two(h));
        for (var d = 0; d < days; d++) {
          label('sched-day', DAYS[d] || ('Day ' + (d + 1)));
          for (var hh = 0; hh < 24; hh++) addCell(d, hh);
        }
        return;
      }
      grid.style.gridTemplateColumns = '2.5rem repeat(' + days + ', minmax(0, 1fr))';
      grid.appendChild(document.createElement('span'));
      for (var dd = 0; dd < days; dd++) label('sched-day', DAYS[dd] || ('Day ' + (dd + 1)));
      for (var hr = 0; hr < 24; hr++) {
        label('sched-hour', two(hr));
        for (var ddd = 0; ddd < days; ddd++) addCell(ddd, hr);
      }
    }
    window.addEventListener('resize', function () {
      if (wide !== null && isWide() !== wide) { build(table.length); draw(); }
    });
    function pick(tab) {
      if (dirty && cur !== tab && !confirm('Discard the unsaved changes to this schedule?')) return;
      tabs.forEach(function (t) { t.setAttribute('aria-selected', t === tab ? 'true' : 'false'); });
      cur = tab;
      table = tab.dataset.table.split('');
      form.type.value = tab.dataset.type;
      form.index.value = tab.dataset.index;
      dirty = false;
      build(table.length);
      draw();
    }
    function set(c, v) {
      var i = +c.dataset.slot;
      if (table[i] !== v) { table[i] = v; dirty = true; draw(); }
    }
    grid.addEventListener('pointerdown', function (e) {
      var c = e.target.closest('.sched-cell');
      if (!c) return;
      painting = table[+c.dataset.slot] === '1' ? '0' : '1';
      set(c, painting);
      e.preventDefault();
    });
    grid.addEventListener('pointerover', function (e) {
      if (painting === null) return;
      var c = e.target.closest('.sched-cell');
      if (c) set(c, painting);
    });
    grid.addEventListener('touchmove', function (e) {
      if (painting === null) return;
      var t = e.touches[0];
      var el = document.elementFromPoint(t.clientX, t.clientY);
      var c = el && el.closest && el.closest('.sched-cell');
      if (c && grid.contains(c)) set(c, painting);
      e.preventDefault();
    }, { passive: false });
    document.addEventListener('pointerup', function () { painting = null; });
    grid.addEventListener('keydown', function (e) {
      var c = e.target.closest('.sched-cell');
      if (c && (e.key === ' ' || e.key === 'Enter')) { set(c, table[+c.dataset.slot] === '1' ? '0' : '1'); e.preventDefault(); }
    });
    sec.querySelector('.sched-all').addEventListener('click', function () { table = table.map(function () { return '1'; }); dirty = true; draw(); });
    sec.querySelector('.sched-none').addEventListener('click', function () { table = table.map(function () { return '0'; }); dirty = true; draw(); });
    tabs.forEach(function (t) { t.addEventListener('click', function () { pick(t); }); });
    var first = tabs.filter(function (t) { return t.getAttribute('aria-selected') === 'true'; })[0] || tabs[0];
    if (first) pick(first);
  });
})();
