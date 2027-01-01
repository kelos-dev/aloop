self.addEventListener('install', event => {
  event.waitUntil(self.skipWaiting());
});

self.addEventListener('push', event => {
  const {tag, body} = event.data?.json() || {};
  event.waitUntil(self.registration.showNotification('aloop', {
    body,
    icon: '/assets/mark.png',
    tag,
  }));
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  event.waitUntil(clients.openWindow('/chat'));
});
