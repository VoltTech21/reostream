// The Frigate rule forms (floodlight, sound on detection): show the chosen
// Frigate camera's labels and zones, and the two times only for "between".
// The server reads only the chosen camera's checkboxes, so this is display.
(function () {
  document.querySelectorAll('form.frigate-form').forEach(function (form) {
    var cam = form.querySelector('select.rule-cam');
    if (cam) {
      cam.addEventListener('change', function () {
        form.querySelectorAll('.rule-for').forEach(function (g) {
          g.hidden = g.dataset.cam !== cam.value;
        });
      });
    }
    var between = form.querySelector('.rule-between');
    form.querySelectorAll('input[name="when"]').forEach(function (r) {
      r.addEventListener('change', function () {
        var on = form.querySelector('input[name="when"]:checked');
        if (between) between.hidden = !on || on.value !== 'between';
      });
    });
  });
})();
