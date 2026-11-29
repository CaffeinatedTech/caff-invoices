// The only hand-written JavaScript in the app, and deliberately tiny.
//
// It exists because the Content Security Policy is `script-src 'self'` with no
// 'unsafe-inline', so an `onsubmit="return confirm(...)"` attribute is blocked by
// the browser — measured, and the result was that every destructive button fired
// without asking. A delegated listener on the document is the same behaviour
// without an inline handler.
//
// This is progressive enhancement, never a guarantee: with JavaScript off the form
// still submits, and the server still refuses what it must refuse. Nothing here
// validates anything or computes money.
document.addEventListener('submit', function (event) {
  var form = event.target;
  if (!(form instanceof HTMLFormElement)) return;
  var message = form.getAttribute('data-confirm');
  if (!message) return;
  if (!window.confirm(message)) {
    event.preventDefault();
  }
});

// Item-code autofill (M15). Choosing a code fills the row's description and unit
// price from the catalogue.
//
// The catalogue arrives as the page's own <option> labels, not as a second fetch:
// the datalist is already in the DOM and the label is "Description — $price", so
// there is no new endpoint, no new JSON shape, and no request per keystroke. The
// server fills the same fields when JavaScript is off, which is what makes this an
// enhancement rather than the only path.
//
// A change event on a code input, delegated so a row added by HTMX is covered
// without re-binding: HTMX swaps the whole lines table, so a listener per input
// would be attached to nodes that no longer exist.
document.addEventListener('change', function (event) {
  var input = event.target;
  if (!(input instanceof HTMLInputElement)) return;
  if (!input.hasAttribute('data-item-code')) return;

  var code = input.value.trim();
  if (!code) return;

  var row = input.closest('tr');
  if (!row) return;
  var description = row.querySelector('[name="line_description"]');
  var price = row.querySelector('[name="line_unit_price"]');
  // Only fill a field the owner has left empty: overwriting a description they
  // typed would silently discard work, and the code alone is a useful annotation.
  if (!description || description.value.trim() !== '') return;
  if (!price || price.value.trim() !== '') return;

  var item = findItem(code);
  if (!item) return;

  description.value = item.description;
  price.value = item.price;
  // Trigger the recalculation the form listens for, so the totals move without the
  // owner having to touch another field.
  var form = input.form;
  if (form) {
    form.dispatchEvent(new Event('change', { bubbles: true }));
  }
});

// findItem looks a code up in the page's datalist, case-insensitively (the
// catalogue's uniqueness rule). It returns null when the code is not a catalogue
// entry — a code from another system is legal on a line, and there is nothing to
// fill in for it.
function findItem(code) {
  var list = document.getElementById('item-codes');
  if (!list) return null;
  var wanted = code.toLowerCase();
  var options = list.options;
  for (var i = 0; i < options.length; i++) {
    if (options[i].value.toLowerCase() !== wanted) continue;
    var label = options[i].label || '';
    // The label is "Description — $1,234.56". Split on the last em dash so a
    // description that itself contains one still parses.
    var at = label.lastIndexOf(' — ');
    if (at < 0) return { description: label, price: '' };
    // The price is a display figure ($ and grouping); strip both so the input
    // takes what the server's parser accepts. No arithmetic happens here.
    var price = label.slice(at + 3).replace(/[$,]/g, '');
    return { description: label.slice(0, at), price: price };
  }
  return null;
}
