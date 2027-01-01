const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {test} = require('node:test');
const {runInNewContext} = require('node:vm');

function loadChat({desktop, search = '', articles = []}) {
  const composer = new EventTarget();
  composer.form = {submissions: 0, requestSubmit() { this.submissions++; }};
  composer.setAttribute = (name, value) => { composer[name] = value; };
  const hint = {id: 'chat-shortcuts', hidden: true};
  const window = new EventTarget();
  window.matchMedia = () => ({matches: desktop});
  const document = new EventTarget();
  const transcript = Object.assign(new EventTarget(), {
    scrollTop: 0,
    getBoundingClientRect: () => ({top: 100}),
    querySelector: () => null,
    querySelectorAll: () => articles
  });
  const interactions = Object.assign(new EventTarget(), {children: [], querySelector: () => null});
  interactions.append = node => interactions.children.push(node);
  document.querySelector = selector => {
    if (selector === '#conversation') return transcript;
    if (selector === '#interactions') return interactions;
    if (selector === '#chat-message') return composer;
    if (selector === '#chat-shortcuts') return hint;
    return Object.assign(new EventTarget(), {querySelector: () => null});
  };
  const context = {document, window, location: {search}, URLSearchParams, requestAnimationFrame() {}};
  runInNewContext(readFileSync(__dirname + '/assets/chat.js', 'utf8'), context);

  function press(options = {}) {
    const event = new Event('keydown', {cancelable: true});
    Object.assign(event, {key: 'Enter'}, options);
    composer.dispatchEvent(event);
    return event.defaultPrevented;
  }

  return {composer, hint, press, transcript, interactions, updateInteractions: context.updateInteractions};
}

test('after sending, keep the sent message in view unless a message or unread divider follows', () => {
  for (const [sibling, top, expected] of [
    ['#interactions', 0, 800],
    ['article', 1020, 920],
    ['.unread-divider', 1020, 920]
  ]) {
    const sent = {
      dataset: {messageId: 'user:one'},
      getBoundingClientRect: () => ({top: 900}),
      nextElementSibling: {
        matches: selectors => selectors.split(/,\s*/).includes(sibling),
        getBoundingClientRect: () => ({top})
      }
    };
    const {transcript} = loadChat({desktop: false, search: '?after=user%3Aone', articles: [sent]});
    assert.equal(transcript.scrollTop, expected, sibling);
  }
});

test('memory links highlight the source message and scroll to it even when a reply follows', () => {
  const classes = new Set();
  const source = {
    dataset: {messageId: 'user:one'},
    classList: classes,
    getBoundingClientRect: () => ({top: 800}),
    nextElementSibling: {matches: () => true, getBoundingClientRect: () => ({top: 960})}
  };
  const {transcript} = loadChat({desktop: true, search: '?source=user%3Aone', articles: [source]});
  assert.equal(transcript.scrollTop, 700);
  assert.ok(classes.has('source'));
});

test('touch keyboards keep Return for new lines', () => {
  const {composer, hint, press} = loadChat({desktop: false});
  composer.value = 'First line';
  assert.equal(press(), false);
  assert.equal(composer.form.submissions, 0);
  assert.equal(hint.hidden, true);
  assert.equal(composer['aria-describedby'], undefined);
});

test('chat composer keyboard shortcuts', () => {
  const {composer, hint, press} = loadChat({desktop: true});
  assert.equal(hint.hidden, false);
  assert.equal(composer['aria-describedby'], hint.id);
  composer.value = 'First line';
  assert.equal(press({shiftKey: true}), false);
  assert.equal(press({key: 'a'}), false);
  assert.equal(press({isComposing: true}), false);
  assert.equal(press({keyCode: 229}), false);
  assert.equal(composer.form.submissions, 0);

  composer.value += '\nSecond line';
  assert.equal(press(), true);
  assert.equal(composer.form.submissions, 1);
  assert.equal(press({repeat: true}), true);
  composer.value = '  \n';
  assert.equal(press(), true);
  assert.equal(composer.form.submissions, 1);
});

test('live messages retain selections on polls and replace withdrawn actions', () => {
  const {interactions, updateInteractions} = loadChat({desktop: true});
  const message = text => ({
    dataset: {interaction: 'digest'}, text,
    querySelector: () => null,
    isEqualNode(other) { return other.text === this.text; },
    replaceWith(other) { interactions.children.splice(interactions.children.indexOf(this), 1, other); },
    remove() { interactions.children.splice(interactions.children.indexOf(this), 1); }
  });
  const poll = (...children) => updateInteractions({children, parentElement: {querySelector: () => null}});
  const form = message('Choose services');
  poll(form);
  poll(message('Choose services'));
  assert.equal(interactions.children[0], form);
  poll(message('Working'));
  assert.deepEqual(interactions.children.map(node => node.text), ['Working']);
  poll();
  assert.equal(interactions.children.length, 0);
});
