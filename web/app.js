// Views and hash routes.
import { $, h, icon, cover, time, count, api, toast, gate } from './dom.js';
import { state, reachable, onState, command, press, ceolReason, start } from './state.js';
import './player.js';

const PAGE = 100;
const MAX_IDS = 1000; // per request, set by the server
const view = $('view');
const scrolls = new Map();
const lists = new Map(); // loaded pages, so that going back keeps the place; a reload reads Plex again
let libraries = null;
let route = '';
let aborter = new AbortController();
let failed = false; // the view shows a load error
let cleanup = () => {};
let onUpdate = () => {};

const usesLibrary = () => !/^#\/((artist|album|playlist|genre)\/|queue|history)/.test(route);
const showLibraryBox = () => { $('library-box').hidden = !(libraries?.length > 1 && usesLibrary()); };
const library = () => {
  const saved = localStorage.getItem('library');
  return libraries.find((l) => l.id === saved) || libraries[0];
};

const loading = () => h('p', { class: 'loading', role: 'status' }, 'Loading…');
const note = (text) => h('p', { class: 'empty' }, text);

function problem(error, retry) {
  failed = true;
  return h('div', { class: 'problem', role: 'alert' },
    h('p', {}, error.message),
    h('button', { type: 'button', onclick: retry }, 'Retry'));
}

function heading(text) {
  document.title = `${text} - plex2ceol`;
  return h('h1', { tabindex: '-1' }, text);
}

/** Fetches, shows progress and errors, then calls show with the data. */
async function load(box, path, show, keep = false) {
  const { signal } = aborter;
  if (keep && lists.has(path)) return show(lists.get(path));
  box.replaceChildren(loading());
  try {
    const data = await api(path, { signal });
    if (signal.aborted) return;
    box.replaceChildren();
    if (keep) lists.set(path, data);
    show(data);
  } catch (error) {
    if (!signal.aborted) box.replaceChildren(problem(error, () => render(false)));
  }
}

async function withLibrary(box, show) {
  if (libraries) return show(library());
  await load(box, '/api/libraries', (data) => {
    libraries = data;
    const select = $('library');
    select.replaceChildren(...data.map((l) => h('option', { value: l.id }, l.title)));
    showLibraryBox();
    if (!data.length) return box.append(note('Plex has no music library.'));
    select.value = library().id;
    show(library());
  });
}

// Cards.

const albumCard = (a) => h('li', {}, h('a', { class: 'card', href: `#/album/${encodeURIComponent(a.id)}` },
  cover(a.id),
  h('span', { class: 'card-title' }, a.title),
  h('span', { class: 'muted card-sub' }, [a.artist, a.year || ''].filter(Boolean).join(', '))));

const artistCard = (a) => h('li', {}, h('a', { class: 'card', href: `#/artist/${encodeURIComponent(a.id)}` },
  cover(a.id),
  h('span', { class: 'card-title' }, a.title)));

const playlistCard = (p) => h('li', {}, h('a', { class: 'card', href: `#/playlist/${encodeURIComponent(p.id)}` },
  cover(`playlist/${p.id}`),
  h('span', { class: 'card-title' }, p.title)));

// Playing and queueing.

/** Replaces the queue. message() is read after the reply, when the queue is the new one. */
async function play(button, body, message) {
  const replaced = state?.queue.length > 0;
  if (await press(button, '/api/play', body)) toast(replaced ? `${message()}. It replaced the queue.` : message());
}

function playTracks(button, tracks, index, label) {
  let from = 0;
  if (tracks.length > MAX_IDS) from = Math.min(index, tracks.length - MAX_IDS);
  const ids = tracks.slice(from, from + MAX_IDS).map((t) => t.id);
  return play(button, { trackIds: ids, start: index - from }, () => `Playing ${label}`);
}

async function queueTracks(button, tracks, label) {
  button.setAttribute('aria-busy', 'true');
  let ok = true;
  for (let i = 0; ok && i < tracks.length; i += MAX_IDS) {
    ok = await command('/api/queue', { trackIds: tracks.slice(i, i + MAX_IDS).map((t) => t.id) });
  }
  button.removeAttribute('aria-busy');
  if (ok) toast(`Added ${label} to the queue`);
}

/** Adds a whole playlist or artist; the server picks the tracks, so count what arrived. */
async function queueSource(button, body, label) {
  const before = state?.queue.length || 0;
  if (await press(button, '/api/queue', body)) {
    toast(`Added ${count(state.queue.length - before, 'track')} ${label} to the queue`);
  }
}

/** A shuffled copy (Fisher-Yates). */
function shuffle(items) {
  const out = [...items];
  for (let i = out.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [out[i], out[j]] = [out[j], out[i]];
  }
  return out;
}

function playButton(props, ...children) {
  const button = h('button', { type: 'button', 'data-ceol': true, ...props }, ...children);
  gate(button, ceolReason());
  return button;
}

/** One row of an album, a playlist or the search results. */
function trackRow(t, playFrom, albumArtist, showAlbum) {
  const by = [t.artist !== albumArtist && t.artist, showAlbum && t.album].filter(Boolean).join(', ');
  return h('li', { class: 'track' },
    h('span', { class: 'track-number num' }, showAlbum ? '' : String(t.number || '')),
    h('span', { class: 'track-text' },
      h('span', { class: 'track-title' }, t.title),
      by && h('span', { class: 'muted' }, by),
      h('span', { class: 'muted meta' }, t.format, t.transcoded && h('span', { class: 'converted' }, 'Converted'))),
    h('span', { class: 'num muted' }, time(t.duration)),
    playButton({
      class: 'icon', 'aria-label': `Play from ${t.title}`, 'data-title': 'Play from here',
      onclick: (e) => playFrom(e.currentTarget),
    }, icon('play')),
    h('button', {
      type: 'button', class: 'icon', 'aria-label': `Add ${t.title} to the queue`, title: 'Add to queue',
      onclick: (e) => queueTracks(e.currentTarget, [t], t.title),
    }, icon('add')));
}

const converted = (tracks) => tracks.some((t) => t.transcoded)
  && note('Plex turns tracks marked Converted into MP3 320 for the CEOL. You cannot seek in them.');

// Views.

/**
 * Fills list with pages of path as the user scrolls. Each item gets `at`, its
 * position in the whole list. onPage sees {total, playlist} and the new items.
 * With `unique`, an item whose property of that name is already listed is dropped.
 */
function paged(box, { key, path, list: listEl, row, append = (items) => listEl.append(...items.map(row)), unique, empty, onPage = () => {} }) {
  const cache = lists.get(key) || { items: [], offset: 0, total: null };
  const status = h('div');
  const more = h('button', { type: 'button', class: 'more' }, 'Load more');
  box.replaceChildren(listEl, status, more);
  const { signal } = aborter;
  const done = () => cache.total !== null && cache.offset >= cache.total;
  let busy = false;
  const observer = new IntersectionObserver((entries) => {
    if (entries.some((e) => e.isIntersecting)) next();
  }, { rootMargin: '600px' });
  cleanup = () => observer.disconnect();

  function show(items) {
    onPage(cache, items);
    append(items);
  }

  function watch() {
    observer.disconnect();
    more.hidden = done();
    if (done()) {
      if (!cache.items.length) status.replaceChildren(note(empty));
    } else observer.observe(more); // observing again reports a button still in view
  }

  async function next() {
    if (busy || done()) return;
    busy = true;
    status.replaceChildren(loading());
    try {
      const join = path.includes('?') ? '&' : '?';
      const data = await api(`${path}${join}offset=${cache.offset}&limit=${PAGE}`, { signal });
      if (signal.aborted) return;
      data.items.forEach((item, i) => { item.at = cache.offset + i; });
      const have = unique && new Set(cache.items.map((item) => item[unique]));
      const items = unique ? data.items.filter((item) => !have.has(item[unique])) : data.items;
      cache.items.push(...items);
      cache.offset += PAGE;
      cache.total = data.total;
      cache.playlist = data.playlist;
      lists.set(key, cache);
      status.replaceChildren();
      show(items);
      watch();
    } catch (error) {
      if (signal.aborted) return;
      observer.disconnect(); // no automatic retry loop
      status.replaceChildren(problem(error, () => { failed = false; status.replaceChildren(); next(); }));
      more.hidden = true;
    }
    busy = false;
  }

  more.addEventListener('click', next);
  if (cache.total === null) return next();
  show(cache.items);
  watch();
}

const grid = () => h('ul', { class: 'grid' });
const libraryPath = (id, rest) => `/api/libraries/${encodeURIComponent(id)}/${rest}`;

function pagedView(kind, title, card) {
  const box = h('div');
  view.append(heading(title), box);
  withLibrary(box, (lib) => paged(box, {
    key: `${lib.id}/${kind}`, path: libraryPath(lib.id, kind), list: grid(), row: card, empty: `No ${kind} in this library.`,
  }));
}

function playlistsView() {
  const box = h('div');
  view.append(heading('Playlists'), box);
  withLibrary(box, (lib) => load(box, libraryPath(lib.id, 'playlists'), ({ items }) => {
    box.append(items.length ? h('ul', { class: 'grid' }, ...items.map(playlistCard)) : note('No playlists in this library.'));
  }, true));
}

function genresView() {
  const box = h('div');
  view.append(heading('Genres'), h('p', { class: 'muted' }, 'Albums without a genre in Plex, their own or their artist’s, are not listed.'), box);
  withLibrary(box, (lib) => load(box, libraryPath(lib.id, 'genres'), ({ items }) => {
    box.append(items.length
      ? h('ul', { class: 'links' }, ...items.map((g) => h('li', {},
        h('a', { href: `#/genre/${encodeURIComponent(lib.id)}/${encodeURIComponent(g.id)}` }, g.title))))
      : note('No genres in this library.'));
  }, true));
}

// The library is part of the address, so that a reload or a shared link finds the genre.
function genreView(libraryId, id) {
  const box = h('div');
  view.append(box);
  load(box, libraryPath(libraryId, 'genres'), ({ items }) => {
    const genre = items.find((g) => g.id === id);
    if (!genre) return box.append(heading('Genre'), note('This genre is not in the library.'));
    const albums = h('div');
    box.append(heading(genre.title),
      h('div', { class: 'actions' }, playButton({
        class: 'primary',
        onclick: (e) => play(e.currentTarget, { library: libraryId, genreId: id, shuffle: true },
          () => `Playing ${count(state.queue.length, 'shuffled track')} from ${genre.title}`),
      }, 'Shuffle')),
      albums);
    paged(albums, {
      key: `${libraryId}/genre/${id}`, path: libraryPath(libraryId, `albums?genre=${encodeURIComponent(id)}`),
      list: grid(), row: albumCard, empty: 'No albums in this genre.',
    });
  }, true);
}

function playlistView(id) {
  const head = h('div');
  const explain = h('div');
  const box = h('div');
  view.append(head, explain, box);
  let title = '';
  let total = 0;

  // One request loads at most MAX_IDS tracks, so say how many arrived.
  const loaded = (what) => (total > MAX_IDS ? `Playing ${count(state.queue.length, `${what}track`)} from ${title}` : '');

  const playFrom = (t) => (button) => play(button, { playlistId: id, start: t.at },
    () => loaded('') || `Playing ${t.title}`);

  function header(info) {
    ({ title } = info.playlist);
    total = info.total;
    const actions = total > 0 && h('div', { class: 'actions' },
      playButton({
        class: 'primary',
        onclick: (e) => play(e.currentTarget, { playlistId: id, start: 0 }, () => loaded('') || `Playing ${title}`),
      }, 'Play'),
      playButton({
        onclick: (e) => play(e.currentTarget, { playlistId: id, shuffle: true }, () => loaded('shuffled ') || `Playing ${title}, shuffled`),
      }, 'Shuffle'),
      h('button', { type: 'button', onclick: (e) => queueSource(e.currentTarget, { playlistId: id }, `from ${title}`) }, 'Add to queue'));
    head.append(h('div', { class: 'album-head' },
      cover(`playlist/${id}`),
      h('div', {},
        heading(title),
        h('p', { class: 'muted num' }, count(total, 'track')),
        total > MAX_IDS && h('p', {}, `One play loads up to ${MAX_IDS} of these tracks.`),
        actions)));
  }

  paged(box, {
    key: `playlist/${id}`, path: `/api/playlists/${encodeURIComponent(id)}/tracks`,
    list: h('ul', { class: 'tracks' }), empty: 'This playlist is empty.',
    row: (t) => trackRow(t, playFrom(t), null, true),
    onPage: (info, items) => {
      if (!head.firstChild) header(info);
      if (!explain.firstChild && converted(items)) explain.append(converted(items));
    },
  });
}

function artistView(id) {
  const box = h('div');
  view.append(box);
  load(box, `/api/artists/${encodeURIComponent(id)}/albums`, ({ artist, items }) => {
    box.append(heading(artist.title));
    if (!items.length) return box.append(note('No albums for this artist.'));
    const playing = (what) => () => `Playing ${count(state.queue.length, `${what}track`)} by ${artist.title}`;
    box.append(h('div', { class: 'actions' },
      playButton({ class: 'primary', onclick: (e) => play(e.currentTarget, { artistId: id }, playing('')) }, 'Play all'),
      playButton({ onclick: (e) => play(e.currentTarget, { artistId: id, shuffle: true }, playing('shuffled ')) }, 'Shuffle'),
      h('button', { type: 'button', onclick: (e) => queueSource(e.currentTarget, { artistId: id }, `by ${artist.title}`) }, 'Add to queue')),
    h('ul', { class: 'grid' }, ...items.map(albumCard)));
  });
}

function albumView(id) {
  const box = h('div');
  view.append(box);
  load(box, `/api/albums/${encodeURIComponent(id)}/tracks`, ({ album, items }) => {
    const total = items.reduce((sum, t) => sum + t.duration, 0);
    const actions = items.length > 0 && h('div', { class: 'actions' },
      playButton({ class: 'primary', onclick: (e) => playTracks(e.currentTarget, items, 0, album.title) }, 'Play album'),
      playButton({
        onclick: (e) => play(e.currentTarget, { trackIds: shuffle(items).slice(0, MAX_IDS).map((t) => t.id) },
          () => `Playing ${album.title}, shuffled`),
      }, 'Shuffle'),
      h('button', { type: 'button', onclick: (e) => queueTracks(e.currentTarget, items, album.title) }, 'Add to queue'));
    box.append(h('div', { class: 'album-head' },
      cover(album.id),
      h('div', {},
        heading(album.title),
        h('p', {}, album.artist),
        h('p', { class: 'muted num' }, [album.year || '', count(items.length, 'track'), time(total)].filter(Boolean).join(', ')),
        actions)));
    if (!items.length) return box.append(note('This album has no tracks.'));
    box.append(converted(items) || '');
    const discs = [...new Set(items.map((t) => t.disc))];
    for (const disc of discs) {
      if (discs.length > 1) box.append(h('h2', {}, `Disc ${disc}`));
      box.append(h('ul', { class: 'tracks' },
        ...items.flatMap((t, i) => (t.disc === disc
          ? [trackRow(t, (button) => playTracks(button, items, i, t.title), album.artist, false)] : []))));
    }
  });
}

function searchView(initial) {
  const results = h('div', { 'aria-live': 'polite' });
  const input = h('input', { type: 'search', id: 'q', autocomplete: 'off', value: initial, enterkeyhint: 'search' });
  let timer;
  let request;
  cleanup = () => { clearTimeout(timer); request?.abort(); };

  function search(lib) {
    clearTimeout(timer);
    request?.abort();
    request = new AbortController();
    const { signal } = request;
    const query = input.value.trim();
    const hash = query ? `#/search?q=${encodeURIComponent(query)}` : '#/search';
    history.replaceState(null, '', hash);
    route = hash;
    if (!query) return results.replaceChildren(note('Search for an artist, album or track.'));
    results.replaceChildren(loading());
    api(`/api/search?library=${encodeURIComponent(lib.id)}&q=${encodeURIComponent(query)}`, { signal }).then((data) => {
      if (signal.aborted) return;
      failed = false;
      const section = (title, list) => list && [h('h2', {}, title), list];
      const parts = [
        section('Artists', data.artists.length && h('ul', { class: 'grid' }, ...data.artists.map(artistCard))),
        section('Albums', data.albums.length && h('ul', { class: 'grid' }, ...data.albums.map(albumCard))),
        section('Tracks', data.tracks.length && h('ul', { class: 'tracks' },
          ...data.tracks.map((t, i) => trackRow(t, (button) => playTracks(button, data.tracks, i, t.title), null, true)))),
      ].flatMap((p) => p || []);
      results.replaceChildren(...(parts.length ? [...parts, converted(data.tracks) || ''] : [note(`Nothing found for "${query}".`)]));
    }, (error) => {
      if (!signal.aborted) results.replaceChildren(problem(error, () => search(lib)));
    });
  }

  const box = h('div');
  view.append(heading('Search'), box);
  withLibrary(box, (lib) => {
    box.replaceChildren(
      h('form', { role: 'search', class: 'search', onsubmit: (e) => { e.preventDefault(); search(lib); } },
        h('label', { for: 'q' }, 'Artist, album or track'),
        h('div', {}, input, h('button', { type: 'submit' }, 'Search'))),
      results);
    input.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(search, 300, lib); });
    search(lib);
  });
}

// Queue and history are two views under one entry of the main navigation.
const tabs = (current) => h('nav', { class: 'tabs', 'aria-label': 'Queue and history' },
  ...[['queue', 'Queue'], ['history', 'History']].map(([id, text]) =>
    h('a', { href: `#/${id}`, 'aria-current': id === current && 'page' }, text)));

function dayLabel(date) {
  const day = new Date();
  if (date.toDateString() === day.toDateString()) return 'Today';
  day.setDate(day.getDate() - 1);
  if (date.toDateString() === day.toDateString()) return 'Yesterday';
  return date.toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' });
}

function historyRow(t) {
  const at = new Date(t.playedAt);
  return h('li', { class: 'track' },
    cover(t.albumId || t.id),
    h('span', { class: 'track-text' },
      h('span', { class: 'track-title' }, t.title),
      h('span', { class: 'muted' }, [t.artist, t.album].filter(Boolean).join(', ')),
      h('time', { class: 'muted num', datetime: t.playedAt }, at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' }))),
    playButton({
      class: 'icon', 'aria-label': `Play ${t.title}`, 'data-title': 'Play this track',
      onclick: (e) => play(e.currentTarget, { trackIds: [t.id] }, () => `Playing ${t.title}`),
    }, icon('play')),
    h('button', {
      type: 'button', class: 'icon', 'aria-label': `Add ${t.title} to the queue`, title: 'Add to queue',
      onclick: (e) => queueTracks(e.currentTarget, [t], t.title),
    }, icon('add')));
}

function historyView() {
  const box = h('div');
  view.append(tabs('history'), heading('History'), box);
  const days = h('div');

  // The list of the day of a play; newer plays go in at the top.
  function dayList(t, atTop) {
    const at = new Date(t.playedAt);
    let section = [...days.children].find((s) => s.dataset.day === at.toDateString());
    if (!section) {
      section = h('section', { 'data-day': at.toDateString(), 'data-at': t.playedAt }, h('h2', {}, dayLabel(at)), h('ul', { class: 'tracks' }));
      if (atTop) days.prepend(section);
      else days.append(section);
    }
    return section.querySelector('ul');
  }

  const { signal } = aborter;
  paged(box, {
    key: 'history', path: '/api/history', list: days, unique: 'playId', empty: 'Nothing has been played yet.',
    append: (items) => items.forEach((t) => dayList(t, false).append(historyRow(t))),
  });

  // Puts the plays made since the list was loaded at the top, without moving what is on screen.
  let refreshing = false;
  async function refresh() {
    const cache = lists.get('history');
    if (!cache || refreshing) return; // the first page is still on its way
    refreshing = true;
    try {
      const known = new Set(cache.items.map((t) => t.playId));
      const fresh = [];
      for (let offset = 0; ; offset += PAGE) {
        const data = await api(`/api/history?offset=${offset}&limit=${PAGE}`, { signal });
        const added = data.items.filter((t) => !known.has(t.playId));
        added.forEach((t) => known.add(t.playId));
        fresh.push(...added);
        cache.total = data.total;
        // Read on until the pages meet what is already listed.
        if (!cache.items.length || added.length < data.items.length || offset + PAGE >= data.total) break;
      }
      if (signal.aborted || !fresh.length) return;
      cache.offset = cache.items.length ? cache.offset + fresh.length : fresh.length;
      cache.items.unshift(...fresh);
      const anchor = scrollY > 0 && [...days.querySelectorAll('li')].find((li) => li.getBoundingClientRect().bottom > 0);
      const before = anchor && anchor.getBoundingClientRect().top;
      for (const t of fresh.reverse()) dayList(t, true).prepend(historyRow(t));
      for (const s of days.children) s.firstChild.textContent = dayLabel(new Date(s.dataset.at)); // past midnight
      box.querySelector('.empty')?.remove();
      if (anchor) scrollBy(0, anchor.getBoundingClientRect().top - before);
    } catch {
      // The banner shows an outage; the next track change tries again.
    } finally {
      refreshing = false;
    }
  }

  let playing;
  let timers = [];
  onUpdate = () => {
    const now = state?.state === 'playing' ? state.queue[state.index]?.entryId : undefined;
    if (now && now !== playing) {
      timers.forEach(clearTimeout);
      // The server saves a play just after the state shows it, so look twice.
      timers = [setTimeout(refresh, 500), setTimeout(refresh, 4000)];
    }
    playing = now;
  };
  const stopPaging = cleanup;
  cleanup = () => { stopPaging(); timers.forEach(clearTimeout); };
  refresh(); // the cached list may be old
}

const MOVES = ['top', 'up', 'down', 'bottom'];

function queueView() {
  const box = h('div');
  view.append(tabs('queue'), heading('Queue'), box);
  let seen; // the queue array on screen; state.js keeps it while queueRev does not change
  let marked;
  let openId = null; // the entry whose move menu is open
  let pending = 0; // moves not answered yet
  let chain = Promise.resolve(); // moves are sent one at a time, in the order pressed

  // Shuffle leaves the current track and those before it where they are.
  const toMix = () => state.queue.length - state.index - 1;
  const at = (entryId) => state.queue.findIndex((t) => t.entryId === entryId);
  const rowOf = (entryId) => box.querySelector(`li[data-id="${CSS.escape(entryId)}"]`);
  const keyed = (key) => box.querySelector(`[data-key="${CSS.escape(key)}"]`);

  const items = MOVES.map((to) => h('button', { type: 'button', 'data-to': to, onclick: () => move(to) }));
  const menu = h('div', { class: 'move-menu', id: 'move-menu', role: 'group' }, ...items);

  function closeMenu() {
    if (openId === null) return;
    const trigger = keyed(`move-${openId}`);
    trigger?.setAttribute('aria-expanded', 'false');
    trigger?.removeAttribute('aria-controls');
    openId = null;
    menu.remove();
  }

  function toggleMenu(entryId) {
    const open = openId !== entryId;
    closeMenu();
    if (!open) return;
    openId = entryId;
    rowOf(entryId).append(menu);
    const trigger = keyed(`move-${entryId}`);
    trigger.setAttribute('aria-expanded', 'true');
    trigger.setAttribute('aria-controls', menu.id);
    updateMenu();
    items.find((item) => !item.hasAttribute('aria-disabled'))?.focus({ preventScroll: true });
    menu.scrollIntoView({ block: 'nearest' });
  }

  // Labels and impossible moves follow the queue; the buttons stay, and so does the focus.
  function updateMenu() {
    if (openId === null) return;
    const i = at(openId);
    if (i < 0) return closeMenu();
    const { title } = state.queue[i];
    const playsNext = state.index >= 0 && i !== state.index;
    const last = i === state.queue.length - 1;
    const text = { top: playsNext ? 'Move to top (play next)' : 'Move to top', up: 'Up', down: 'Down', bottom: 'Move to bottom' };
    const reason = {
      top: playsNext ? (i === state.index + 1 && 'This track already plays next') : (i === 0 && 'This track is already first'),
      up: i === 0 && 'This track is already first',
      down: last && 'This track is already last',
      bottom: last && 'This track is already last',
    };
    menu.setAttribute('aria-label', `Move ${title}`);
    for (const item of items) {
      const { to } = item.dataset;
      if (item.textContent !== text[to]) item.textContent = text[to];
      item.setAttribute('aria-label', `${text[to]}: ${title}`);
      // While moves are under way the positions are old; the server ignores an impossible one.
      gate(item, pending ? '' : reason[to] || '');
    }
  }

  function move(to) {
    const entryId = openId;
    const step = to === 'up' || to === 'down';
    const item = items[MOVES.indexOf(to)];
    if (!step) {
      closeMenu();
      keyed(`move-${entryId}`).focus({ preventScroll: true });
    }
    pending++;
    updateMenu();
    chain = chain.then(async () => {
      const before = item.getBoundingClientRect().top;
      const ok = await command(`/api/queue/${encodeURIComponent(entryId)}/move`, { to });
      pending--;
      if (!box.isConnected) return;
      updateMenu();
      const row = rowOf(entryId);
      if (!ok || !row) return;
      // Keep the pressed button where it was, so that it can be pressed again.
      // A tall row need not fit between the bars, so only the button is kept in view then.
      if (step && item.isConnected && openId === entryId) {
        scrollBy(0, item.getBoundingClientRect().top - before);
        item.scrollIntoView({ block: 'nearest' });
      } else row.scrollIntoView({ block: 'nearest' });
      if (pending) return;
      const i = at(entryId);
      // Short: the focused button already names the track.
      toast(`Moved to position ${i + 1} of ${state.queue.length}${state.index >= 0 && i === state.index + 1 ? ', plays next' : ''}`);
    });
  }

  function queueRow(t) {
    return h('li', { class: 'track', 'data-id': t.entryId,
      draggable: 'true',
      ondragstart: (e) => { e.dataTransfer.setData('text/plain', t.entryId); e.dataTransfer.effectAllowed = 'move'; },
      ondragover: (e) => { e.preventDefault(); e.dataTransfer.dropEffect = 'move'; },
      ondrop: async (e) => {
        e.preventDefault();
        const source = e.dataTransfer.getData('text/plain');
        if (source === t.entryId || at(source) < 0) return;
        const after = e.clientY > e.currentTarget.getBoundingClientRect().top + e.currentTarget.offsetHeight / 2;
        const next = state.queue[at(t.entryId) + 1];
        const to = after ? (next ? `before:${next.entryId}` : 'bottom') : `before:${t.entryId}`;
        if (await command(`/api/queue/${encodeURIComponent(source)}/move`, { to })) toast('Queue reordered');
      },
    },
      h('span', { class: 'track-number num' }),
      h('span', { class: 'track-text' },
        h('span', { class: 'track-title' }, t.title),
        h('span', { class: 'muted' }, t.artist),
        h('span', { class: 'muted played' }, 'Played')),
      h('span', { class: 'num muted' }, time(t.duration)),
      h('span', { class: 'row-actions' },
        h('button', { type: 'button', title: 'Move this track to play next',
          onclick: (e) => press(e.currentTarget, `/api/queue/${encodeURIComponent(t.entryId)}/move`, { to: 'top' }),
        }, 'Play next'),
        playButton({
          class: 'icon', 'data-key': `play-${t.entryId}`, 'aria-label': `Play ${t.title}`, 'data-title': 'Play',
          onclick: (e) => press(e.currentTarget, '/api/jump', { entryId: t.entryId }),
        }, icon('play')),
        h('button', {
          type: 'button', class: 'icon', 'data-key': `move-${t.entryId}`, title: 'Move', 'data-title': 'Move',
          'aria-label': `Move ${t.title}`, 'aria-expanded': 'false',
          onclick: () => toggleMenu(t.entryId),
        }, icon('move')),
        h('button', {
          type: 'button', class: 'icon', 'data-key': `remove-${t.entryId}`, title: 'Remove',
          'aria-label': `Remove ${t.title} from the queue`,
          onclick: (e) => press(e.currentTarget, `/api/queue/${encodeURIComponent(t.entryId)}`, undefined, 'DELETE'),
        }, icon('remove'))));
  }

  function actions() {
    return h('div', { class: 'actions' },
      h('button', { type: 'button', 'data-key': 'repeat',
        onclick: (e) => press(e.currentTarget, '/api/queue/repeat', { enabled: !state.repeat }),
      }, 'Repeat queue'),
      h('button', {
        type: 'button', 'data-key': 'shuffle',
        onclick: async (e) => {
          const next = state.index >= 0 ? 'the next ' : '';
          // It does not need the CEOL, so it is not gated on it.
          if (await press(e.currentTarget, '/api/queue/shuffle')) toast(`Shuffled ${next}${count(toMix(), 'track')}`);
        },
      }, 'Shuffle'),
      h('button', {
        type: 'button', 'data-key': 'save',
        onclick: async (e) => {
          const title = prompt('Name the new Plex playlist')?.trim();
          if (title === '') return toast('Enter a playlist name');
          if (title && await press(e.currentTarget, '/api/queue/playlist', { title })) {
            toast(`Saved “${title}” to Plex`);
          }
        },
      }, 'Save as Plex playlist'),
      h('button', {
        type: 'button', 'data-key': 'clear',
        onclick: (e) => {
          if (confirm(`Clear all ${count(state.queue.length, 'track')} from the queue? Playback stops.`)) {
            press(e.currentTarget, '/api/queue', undefined, 'DELETE');
          }
        },
      }, 'Clear queue'),
      h('span', { class: 'muted', 'data-count': true }));
  }

  // Keeps the rows there are and moves them, so that focus and the open menu survive.
  function sync() {
    const focused = box.contains(document.activeElement) ? document.activeElement : null;
    const position = focused ? [...box.querySelectorAll('li')].indexOf(focused.closest('li')) : -1;
    const top = scrollY;

    if (!state.queue.length) {
      closeMenu();
      box.replaceChildren(note('The queue is empty. Open an album or a playlist to add music.'));
    } else {
      let list = box.querySelector('ol');
      if (!list) {
        list = h('ol', { class: 'tracks queue' });
        box.replaceChildren(actions(), list);
      }
      const wanted = new Set(state.queue.map((t) => t.entryId));
      for (const row of [...list.children]) if (!wanted.has(row.dataset.id)) row.remove();
      const rows = new Map([...list.children].map((row) => [row.dataset.id, row]));
      state.queue.forEach((t, i) => {
        const row = rows.get(t.entryId) || queueRow(t);
        if (list.children[i] !== row) list.insertBefore(row, list.children[i] || null);
        const number = String(i + 1);
        if (row.firstChild.textContent !== number) row.firstChild.textContent = number;
        row.classList.toggle('was-played', t.played);
      });
      box.querySelector('[data-count]').textContent = count(state.queue.length, 'track');
    }
    marked = '';
    scrollTo(0, top);
    if (!focused || document.activeElement === focused) return;
    // A moved row loses the focus. A removed one hands it to the row in its place.
    const rows = box.querySelectorAll('li');
    const near = rows[Math.min(position, rows.length - 1)]?.querySelector('[data-key^="remove"]');
    (focused.isConnected ? focused : near || view.querySelector('h1')).focus({ preventScroll: true });
  }

  // A track change touches two rows, not all of them.
  function mark() {
    const signature = `${state.index}/${state.state}`;
    if (signature === marked) return;
    marked = signature;
    const mix = box.querySelector('[data-key="shuffle"]');
    if (mix) gate(mix, toMix() < 2 ? 'There are no more tracks to shuffle' : '');
    const old = box.querySelector('li.current');
    old?.classList.remove('current');
    old?.removeAttribute('aria-current');
    old?.querySelector('.marker').remove();
    const row = box.querySelector('ol')?.children[state.index];
    if (!row) return;
    row.classList.add('current');
    row.setAttribute('aria-current', 'true');
    row.querySelector('.track-text').append(h('span', { class: 'marker' },
      { playing: 'Now playing', paused: 'Paused', loading: 'Loading', stopped: 'Current' }[state.state]));
  }

  box.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || openId === null) return;
    const trigger = keyed(`move-${openId}`);
    closeMenu();
    trigger.focus();
  });
  const outside = (e) => {
    if (!e.target.closest('.move-menu, [data-key^="move-"]')) closeMenu();
  };
  document.addEventListener('click', outside);
  cleanup = () => document.removeEventListener('click', outside);

  onUpdate = () => {
    if (!state) return box.replaceChildren(reachable ? loading() : note('The queue is shown when plex2ceol answers.'));
    if (state.queue !== seen) {
      seen = state.queue;
      sync();
    }
    const repeat = keyed('repeat');
    if (repeat) {
      repeat.setAttribute('aria-pressed', String(!!state.repeat));
      repeat.textContent = state.repeat ? 'Repeat queue on' : 'Repeat queue off';
    }
    mark();
    updateMenu();
  };
  onUpdate();
}

// Router.

function render(moveFocus) {
  cleanup();
  aborter.abort();
  aborter = new AbortController();
  cleanup = onUpdate = () => {};
  failed = false;
  route = location.hash || '#/albums';
  const [path, query] = route.slice(2).split('?');
  const [name, id = '', sub = ''] = path.split('/');
  view.replaceChildren();
  showLibraryBox();
  if (name === 'artists') pagedView('artists', 'Artists', artistCard);
  else if (name === 'artist') artistView(id);
  else if (name === 'album') albumView(id);
  else if (name === 'playlists') playlistsView();
  else if (name === 'playlist') playlistView(id);
  else if (name === 'genres') genresView();
  else if (name === 'genre') genreView(id, sub);
  else if (name === 'search') searchView(new URLSearchParams(query).get('q') || '');
  else if (name === 'queue') queueView();
  else if (name === 'history') historyView();
  else pagedView('albums', 'Albums', albumCard);

  const section = { artist: 'artists', album: 'albums', playlist: 'playlists', genre: 'genres', history: 'queue', '': 'albums' }[name] ?? name;
  for (const link of document.querySelectorAll('[data-nav]')) {
    if (link.dataset.nav === section) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  window.scrollTo(0, scrolls.get(route) || 0);
  if (moveFocus) focusHeading();
}

// Most headings arrive with their data.
function focusHeading() {
  const target = view.querySelector('h1');
  if (target) return target.focus({ preventScroll: true });
  view.focus({ preventScroll: true });
  const observer = new MutationObserver(() => {
    const h1 = view.querySelector('h1');
    if (!h1) return;
    observer.disconnect();
    if (document.activeElement === view) h1.focus({ preventScroll: true });
  });
  observer.observe(view, { childList: true, subtree: true });
  aborter.signal.addEventListener('abort', () => observer.disconnect());
}

history.scrollRestoration = 'manual';
addEventListener('hashchange', () => {
  scrolls.set(route, scrollY);
  render(true);
});
$('library').addEventListener('change', (e) => {
  localStorage.setItem('library', e.target.value);
  scrolls.clear();
  render(false);
});
$('skip').addEventListener('click', (e) => { e.preventDefault(); view.focus({ preventScroll: true }); scrollTo(0, 0); });

let wasUp = false;
let gated; // new buttons are gated when made
onState(() => {
  const up = reachable && !!state?.plex.online;
  if (up && !wasUp && failed) render(false); // the server or Plex came back
  wasUp = up;
  const reason = ceolReason();
  if (reason !== gated) for (const button of view.querySelectorAll('[data-ceol]')) gate(button, reason);
  gated = reason;
  const n = state?.queue.length || 0;
  $('queue-count').textContent = n || '';
  onUpdate();
});

render(false);
start();
