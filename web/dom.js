// DOM, API and message helpers. Library text only ever reaches the page as text nodes.

export const $ = (id) => document.getElementById(id);

export function h(tag, props = {}, ...children) {
  const el = document.createElement(tag);
  for (const [name, value] of Object.entries(props)) {
    if (value == null || value === false) continue;
    if (name.startsWith('on')) el.addEventListener(name.slice(2), value);
    else el.setAttribute(name, value === true ? '' : value);
  }
  el.append(...children.filter((c) => c != null && c !== false));
  return el;
}

const paths = {
  play: 'M8 5v14l11-7z',
  pause: 'M7 5h3.5v14H7zM13.5 5H17v14h-3.5z',
  stop: 'M6.5 6.5h11v11h-11z',
  prev: 'M6 5h2.5v14H6zM19 5v14L9 12z',
  next: 'M15.500 5H18v14h-2.500zM5 5l10 7-10 7z',
  add: 'M11 5h2v6h6v2h-6v6h-2v-6H5v-2h6z',
  move: 'M12 2.5 17 8h-3.500v8H17l-5 5.500L7 16h3.500V8H7z',
  remove: 'M6.4 5 12 10.600 17.600 5 19 6.400 13.400 12 19 17.600 17.600 19 12 13.400 6.400 19 5 17.600 10.600 12 5 6.400z',
  volume: 'M4 9v6h4l5 5V4L8 9zM16 8.500v7c1.500-.700 2.500-2 2.500-3.500s-1-2.800-2.500-3.500z',
  disc: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zm0 1.500a7.500 7.500 0 1 1 0 15 7.500 7.500 0 0 1 0-15zM12 9.500a2.500 2.500 0 1 0 0 5 2.500 2.500 0 0 0 0-5z',
};

export function icon(name) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('focusable', 'false');
  const path = document.createElementNS(ns, 'path');
  path.setAttribute('d', paths[name]);
  svg.append(path);
  return svg;
}

/** A square cover with a drawn fallback underneath; a missing image is removed. */
export function cover(id) {
  const box = h('span', { class: 'cover' }, icon('disc'));
  setCover(box, id);
  return box;
}

export function setCover(box, id) {
  if (box.dataset.art === (id || '')) return;
  box.dataset.art = id || '';
  box.querySelector('img')?.remove();
  if (!box.querySelector('svg')) box.append(icon('disc'));
  if (!id) return;
  const img = h('img', { alt: '', loading: 'lazy', decoding: 'async', onerror: () => img.remove() });
  img.src = `art/${id.split('/').map(encodeURIComponent).join('/')}`;
  box.append(img);
}

export function time(seconds) {
  const s = Math.max(0, Math.floor(seconds || 0));
  const two = (n) => String(n).padStart(2, '0');
  const hours = Math.floor(s / 3600);
  const minutes = Math.floor(s / 60) % 60;
  return (hours ? `${hours}:${two(minutes)}` : String(minutes)) + `:${two(s % 60)}`;
}

export const sentence = (text) => text.charAt(0).toUpperCase() + text.slice(1);
export const count = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

export class Unreachable extends Error {
  constructor() { super('Cannot reach plex2ceol'); }
}

/** JSON request. Server errors carry a text written for users. */
export async function api(path, { method = 'GET', body, signal, timeout = 60000 } = {}) {
  const limit = AbortSignal.timeout(timeout);
  let response, data;
  try {
    response = await fetch(path.replace(/^\//, ''), {
      method,
      signal: signal ? AbortSignal.any([signal, limit]) : limit,
      headers: body ? { 'Content-Type': 'application/json' } : {},
      body: body && JSON.stringify(body),
    });
    data = await response.json();
  } catch (error) {
    if (signal?.aborted) throw error;
    throw new Unreachable();
  }
  if (!response.ok) throw new Error(sentence(data.error || `Request failed (${response.status})`));
  return data;
}

let toastTimer;
export function toast(message) {
  const box = $('toast');
  clearTimeout(toastTimer);
  // Emptied first, so that a screen reader repeats the same message.
  box.textContent = '';
  requestAnimationFrame(() => { box.textContent = message; });
  toastTimer = setTimeout(() => { box.textContent = ''; }, 6000);
}

/** Disable with a reason. aria-disabled keeps the control focusable and tappable. */
export function gate(el, reason) {
  if (reason) {
    el.setAttribute('aria-disabled', 'true');
    el.title = reason;
  } else {
    el.removeAttribute('aria-disabled');
    el.title = el.dataset.title || '';
  }
}

// One place for "tapped a disabled control" and "tapped a busy one".
document.addEventListener('click', (event) => {
  const el = event.target.closest?.('[aria-disabled="true"], [aria-busy="true"]');
  if (!el || el.matches('input')) return;
  event.preventDefault();
  event.stopImmediatePropagation();
  if (el.getAttribute('aria-disabled') === 'true') toast(el.title);
}, true);
