self.addEventListener('push', event => {
  const {id, role} = event.data?.json() || {};
  event.waitUntil(self.registration.showNotification('aloop', {
    body: role === 'assistant' ? 'You have a new chat reply.' : 'You have a new agent notification.',
    icon: '/assets/mark.png',
    tag: id,
  }));
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  event.waitUntil(clients.openWindow('/chat'));
});
