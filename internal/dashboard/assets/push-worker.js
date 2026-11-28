self.addEventListener('push', event => {
  const {id, role} = event.data?.json() || {};
  event.waitUntil(self.registration.showNotification('aloop', {
    body: role === 'assistant' ? 'You have a new chat reply.' : 'You have a new agent notification.',
    icon: '/assets/mark.png',
    tag: id,
    data: {id},
  }));
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  const id = event.notification.data?.id;
  const url = new URL(id ? '/chat' : '/notifications', self.location.origin);
  if (id) {
    url.searchParams.set('reply', id);
    url.hash = 'compose';
  }
  event.waitUntil(clients.openWindow(url.href));
});
