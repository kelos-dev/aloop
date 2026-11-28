const panel = document.querySelector('.browser-notifications');
const toggle = document.querySelector('#push-toggle');
const status = document.querySelector('#push-status');
let registration;
let subscription;
const publicKey = Uint8Array.from(atob(panel.dataset.publicKey.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));

function showSetting() {
  status.textContent = subscription
    ? 'Agent alerts and chat replies are enabled on this device.'
    : 'Get agent alerts and chat replies on this device, even with the tab closed.';
  toggle.textContent = subscription ? 'Disable notifications' : 'Enable notifications';
  toggle.hidden = false;
  toggle.disabled = false;
  if (Notification.permission === 'denied') {
    status.textContent = 'Notifications are blocked. Allow them in your browser’s site settings.';
    toggle.hidden = true;
  }
}

async function saveSubscription(method, sub) {
  const response = await fetch('/notifications/subscription', {
    method, headers: {'Content-Type': 'application/json'}, body: JSON.stringify(sub),
  });
  if (!response.ok) throw new Error('Unable to save subscription');
}

async function initialize() {
  if (!window.isSecureContext || !('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) {
    status.textContent = 'This browser needs Web Push and a secure connection. On iPhone or iPad, open aloop from the Home Screen.';
    return;
  }
  try {
    await navigator.serviceWorker.register('/push-worker.js');
    registration = await navigator.serviceWorker.ready;
    subscription = await registration.pushManager.getSubscription();
    if (subscription) {
      const key = new Uint8Array(subscription.options.applicationServerKey);
      if (key.length !== publicKey.length || !key.every((v, i) => v === publicKey[i])) {
        await subscription.unsubscribe();
        subscription = null;
      } else {
        await saveSubscription('POST', subscription);
      }
    }
    showSetting();
  } catch {
    status.textContent = 'Couldn’t load browser notification settings. Refresh to try again.';
  }
}

toggle.addEventListener('click', async () => {
  toggle.disabled = true;
  try {
    if (subscription) {
      await saveSubscription('DELETE', subscription);
      await subscription.unsubscribe();
      subscription = null;
    } else {
      if (await Notification.requestPermission() !== 'granted') {
        showSetting();
        return;
      }
      const sub = await registration.pushManager.subscribe({userVisibleOnly: true, applicationServerKey: publicKey});
      await saveSubscription('POST', sub);
      subscription = sub;
    }
    showSetting();
  } catch {
    status.textContent = 'Couldn’t update browser notifications. Try again.';
    toggle.disabled = false;
  }
});

initialize();
