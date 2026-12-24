// The server state: polling and commands.
import { api, toast, Unreachable } from './dom.js';

export let state = null;
export let reachable = true;

const listeners = [];
export const onState = (f) => listeners.push(f);
const notify = () => listeners.forEach((f) => f());

// Bumped when a command is sent and when its result is applied. A poll that saw
// a change while it was in flight is older than that command and is dropped.
let epoch = 0;
let sent = 0;
let applied = 0;
let timer;
let polling = false;

// A queue with the same queueRev is the same queue, and a poll leaves it out
// (null). Keeping the old array lets views see that nothing changed. The server
// starts queueRev at a random number, so a restart does not repeat one.
function adopt(next) {
  if (state && next.queueRev !== undefined && next.queueRev === state.queueRev) next.queue = state.queue;
  else if (!next.queue) return; // never pair the kept queue with another rev
  state = next;
}

function schedule() {
  clearTimeout(timer);
  if (document.hidden) return;
  const busy = state && (state.state === 'playing' || state.state === 'loading');
  timer = setTimeout(poll, !reachable ? 3000 : busy ? 1000 : 5000);
}

async function poll() {
  clearTimeout(timer);
  if (polling) return;
  polling = true;
  const started = epoch;
  try {
    const known = state?.queueRev !== undefined ? `?rev=${state.queueRev}` : '';
    const next = await api(`/api/state${known}`, { timeout: 8000 });
    reachable = true;
    if (started === epoch) adopt(next);
  } catch {
    reachable = false;
  }
  polling = false;
  notify();
  schedule();
}

/** Sends a command. Its reply is the new state. Resolves to false if it failed. */
export async function command(path, body, method = 'POST') {
  const id = ++sent;
  epoch++;
  try {
    const next = await api(path, { method, body });
    reachable = true;
    if (id > applied) {
      applied = id;
      epoch++;
      adopt(next);
    }
    notify();
    return true;
  } catch (error) {
    if (error instanceof Unreachable) reachable = false;
    toast(error.message);
    notify();
    return false;
  } finally {
    schedule();
  }
}

/** command() with the pressed control marked busy until the reply. */
export async function press(button, path, body, method) {
  button.setAttribute('aria-busy', 'true');
  try {
    return await command(path, body, method);
  } finally {
    button.removeAttribute('aria-busy');
  }
}

export function ceolReason() {
  if (!reachable) return 'Cannot reach plex2ceol';
  if (!state) return 'Still connecting to plex2ceol';
  if (!state.renderer.online) return 'The CEOL is not reachable';
  return '';
}

export function start() {
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) clearTimeout(timer);
    else poll();
  });
  poll();
}
