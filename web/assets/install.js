if ('serviceWorker' in navigator) navigator.serviceWorker.register('/sw.js').catch(console.warn);

function instructions() {
  const ua = navigator.userAgent;
  if (!isSecureContext) return 'Open URDP over HTTPS to install the app.';
  if (/iPhone|iPad|iPod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)) {
    return 'In Safari, tap Share → Add to Home Screen. Turn on Open as Web App if offered, then tap Add.';
  }
  if (/Android/.test(ua)) return 'In your browser menu, choose Install app or Add to Home screen.';
  if (/Edg\//.test(ua)) {
    return 'In Edge, choose … → More tools → Apps → Install this site as an app. If URDP is already installed, open edge://apps to launch it.';
  }
  if (/Chrome\//.test(ua)) return 'In Chrome, choose ⋮ → Cast, save, and share → Install page as app. If URDP is already installed, open chrome://apps to launch it.';
  if (/Safari\//.test(ua)) return 'In Safari, choose Share → Add to Dock, then click Add.';
  return 'Open this site in Edge or Chrome and use the browser menu to install URDP.';
}

function showInstructions() {
  const dialog = document.createElement('dialog');
  dialog.id = 'install-help';
  dialog.setAttribute('aria-labelledby', 'install-title');
  dialog.innerHTML = '<h2 id="install-title">Install URDP</h2><p></p><form method="dialog"><button>Close</button></form>';
  dialog.querySelector('p').textContent = instructions();
  // Keep dialog navigation and Escape local while a stream has focus.
  for (const type of ['keydown', 'keyup']) dialog.addEventListener(type, e => e.stopPropagation());
  dialog.onclose = () => dialog.remove();
  document.body.append(dialog);
  dialog.showModal();
}

const buttons = document.querySelectorAll('[data-install]');
const appMode = matchMedia('(display-mode: standalone), (display-mode: window-controls-overlay)');
if (!appMode.matches && !navigator.standalone) {
  let prompt;
  window.addEventListener('beforeinstallprompt', e => {
    e.preventDefault();
    prompt = e;
  });
  window.addEventListener('appinstalled', () => {
    prompt = null;
    for (const button of buttons) button.hidden = true;
    document.getElementById('install-help')?.close();
  });
  for (const button of buttons) {
    button.hidden = false;
    button.onclick = async () => {
      // A native prompt is single use. Keep the menu instructions available
      // even when the browser suppresses or the user dismisses the prompt.
      if (prompt) {
        const request = prompt;
        prompt = null;
        try {
          await request.prompt();
          return;
        } catch { /* expired prompt */ }
      }
      showInstructions();
    };
  }
}
