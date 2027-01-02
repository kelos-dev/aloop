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
    scrollHeight: 0,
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

  return {context, composer, hint, press, transcript, interactions, updateInteractions: context.updateInteractions};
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

function stepsChat(search = '') {
  const {context, transcript} = loadChat({desktop: true, search});
  const timers = [];
  const requests = [];
  const responses = [];
  context.window.clearTimeout = () => {};
  context.window.setTimeout = fn => timers.push(fn);
  context.fetch = async (url, options) => {
    requests.push([url, options.cache]);
    const response = responses.shift();
    return {ok: typeof response !== 'number', status: response, text: () => response};
  };
  context.DOMParser = class {
    parseFromString(steps) { return {querySelector: () => steps}; }
  };
  context.document.createElement = () => ({
    setAttribute(name, value) { this[name] = value; },
    addEventListener(name, fn) { this[name] = fn; },
    querySelector() { return this.content?.dataset ? this.content : null; },
    replaceChildren(content, retry) { Object.assign(this, {content, retry}); },
    remove() { this.isConnected = false; }
  });
  const message = {
    querySelector() { return null; },
    after(panel) {
      this.nextElementSibling = panel;
      panel.previousElementSibling = this;
      panel.isConnected = true;
    }
  };
  const link = {closest: () => message, href: '/chat/steps?question=user%3aone'};
  return {context, transcript, message, link, timers, requests, responses};
}

function steps(attempt, running = false, calls = []) {
  return {
    dataset: {attempt},
    hasAttribute: () => running,
    toggleAttribute(name, value) { running = value; },
    querySelector: selector => selector === 'details' ? calls[0] : {replaceWith() {}, scrollIntoView() {}},
    querySelectorAll: () => calls,
    append: call => calls.push(call)
  };
}

test('Steps loads on demand, retries sign-in failures and stops refreshing on close', async () => {
  const {context, message, link, timers, requests, responses} = stepsChat();
  const live = steps('a', true);
  responses.push(401, live);
  assert.equal(requests.length, 0);
  await context.toggleSteps(link);
  const panel = message.nextElementSibling;
  assert.equal(link.ariaExpanded, 'true');
  assert.equal(panel['aria-live'], 'off');
  assert.match(panel.content, /Sign in/);
  await panel.retry.click();
  assert.equal(panel.content, live);
  assert.deepEqual(requests, [[link.href, 'no-store'], [link.href, 'no-store']]);
  context.toggleSteps(link);
  assert.equal(link.ariaExpanded, 'false');
  assert.equal(panel.isConnected, false);
  await timers.shift()();
  assert.equal(requests.length, 2);
});

test('open Steps follows the answer, keeps the expanded input and stops after memory', async () => {
  const {context, transcript, message, link, timers, responses} = stepsChat();
  const field = {scrollTop: 75};
  const model = {
    open: true, children: [field],
    running: true, hasAttribute() { return this.running; }, removeAttribute() { this.running = false; },
    firstElementChild: {replaceChildren() {}},
    append(...fields) { this.children.push(...fields); }
  };
  const reply = {textContent: 'Raw reply'};
  const finished = {hasAttribute: () => false, firstElementChild: {childNodes: []}, children: [field, reply]};
  const memory = {hasAttribute: () => true};
  const calls = [model];
  responses.push(steps('a', true, calls), steps('a', true, [finished, memory]), steps('a', false, [finished, memory]));
  const waiting = {querySelector: () => link, remove() { this.removed = true; }};
  const replyLink = {hidden: true};
  message.querySelector = selector => selector.includes('small') ? waiting : replyLink;
  await context.toggleSteps(link);
  const panel = message.nextElementSibling;
  panel.getBoundingClientRect = () => ({top: panel.previousElementSibling === message ? 120 : 220, bottom: 520});
  panel.contains = () => false;
  panel.querySelectorAll = () => [field];
  const answerLink = {};
  const answer = {
    querySelector: selector => selector === '.steps-link' ? answerLink : null,
    after(panel) {
      message.after.call(this, panel);
      field.scrollTop = 0;
    }
  };
  transcript.getBoundingClientRect = () => ({top: 100, bottom: 600});
  context.finishQuestion(message);
  assert.equal(waiting.removed, undefined);
  context.finishQuestion(message, answer);
  assert.equal(waiting.removed, true);
  assert.equal(replyLink.hidden, false);
  assert.equal(answer.nextElementSibling, panel);
  assert.equal(answerLink.ariaExpanded, 'true');
  assert.equal(transcript.scrollTop, 100);
  await timers.shift()();
  assert.deepEqual(calls, [model, memory]);
  assert.equal(model.open, true);
  assert.equal(model.children[0].scrollTop, 75);
  assert.equal(model.children[1], reply);
  await timers.shift()();
  assert.equal(timers.length, 0);
});

test('Steps pauses in a hidden tab and removes recorded content on an empty response', async () => {
  const {context, message, link, timers, requests, responses} = stepsChat();
  const removed = steps();
  responses.push(steps('a', true), removed);
  await context.toggleSteps(link);
  context.document.hidden = true;
  await timers.shift()();
  assert.equal(requests.length, 1);
  context.document.hidden = false;
  await timers.shift()();
  assert.equal(message.nextElementSibling.content, removed);
  assert.equal(timers.length, 0);
});

test('Chat history checks for expired recordings without fetching their contents again', async () => {
  const {context, transcript, link, timers, responses} = stepsChat('?before=user%3Atwo');
  const completed = steps('one');
  responses.push(completed);
  transcript.querySelector = selector => selector.includes('.inline-steps') ? completed : null;
  await context.toggleSteps(link);
  assert.deepEqual(timers, [context.refreshChat]);
  let removed = false;
  completed.replaceWith = () => { removed = true; };
  context.discardMissingSteps([completed], 'one two');
  assert.equal(removed, false);
  context.discardMissingSteps([completed], 'two');
  assert.equal(removed, true);
});
