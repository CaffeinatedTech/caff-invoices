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
