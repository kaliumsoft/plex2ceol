// The player bar and the status banners.
import { $, icon, setCover, time, sentence, toast, gate } from './dom.js';
import { state, reachable, onState, command, press, ceolReason } from './state.js';

const seek = $('seek');
const volume = $('volume');
let seeking = false;
let dragging = false;
let wanted = null; // volume still to be sent
let sending = false;
let dismissed = '';

for (const [id, name] of [['prev', 'prev'], ['stop', 'stop'], ['next', 'next']]) $(id).append(icon(name));
$('play').append(icon('play'));
$('vol-icon').append(icon('volume'));
$('now-art').append(icon('disc'));

const current = () => (state && state.index >= 0 ? state.queue[state.index] : null);

function transportReasons() {
  const base = ceolReason();
  if (base) return { prev: base, play: base, stop: base, next: base };
  const empty = state.queue.length === 0;
  return {
    prev: empty ? 'The queue is empty' : '',
    play: empty ? 'The queue is empty. Play an album first.' : '',
    stop: state.state === 'stopped' ? 'Nothing is playing' : '',
    next: empty ? 'The queue is empty' : state.index >= state.queue.length - 1 ? 'This is the last track' : '',
  };
}

function seekReason() {
  const base = ceolReason();
  if (base) return base;
  if (current()?.transcoded) return 'Seeking is not available: Plex converts this track';
  if (state.state === 'loading') return 'Seeking is not available while the track loads';
  if (state.state === 'stopped') return 'Nothing is playing';
  if (!state.seekable) return 'Seeking is not available now';
  if (!state.duration) return 'Seeking is not available: the track length is unknown';
  return '';
}

const volumeReason = () => ceolReason() || (state.volume == null ? 'The CEOL has not reported its volume' : '');

function showPosition(seconds) {
  $('pos').textContent = time(seconds);
  seek.setAttribute('aria-valuetext', `${time(seconds)} of ${time(state?.duration)}`);
}

function setText(el, text) {
  if (el.textContent !== text) el.textContent = text;
}

function banner(id, text) {
  const el = $(id);
  const target = el.querySelector('span') || el;
  setText(target, text);
  el.hidden = !text;
}

function render() {
  banner('ban-app', reachable ? '' : 'Cannot reach plex2ceol. Trying again.');
  const up = reachable && state;
  banner('ban-ceol', up && !state.renderer.online
    ? `${sentence(state.renderer.error || 'the CEOL is not reachable')}. Trying again. You can still browse and fill the queue.` : '');
  banner('ban-plex', up && !state.plex.online && state.plex.error && state.plex.error !== 'not contacted yet'
    ? `${sentence(state.plex.error)}.` : '');
  if (up && !state.error) dismissed = '';
  banner('ban-play', up && state.error !== dismissed ? sentence(state.error) : '');

  const reasons = transportReasons();
  for (const [id, reason] of Object.entries(reasons)) gate($(id), reason);
  const active = state?.state === 'playing' || state?.state === 'loading';
  const play = $('play');
  play.setAttribute('aria-label', active ? 'Pause' : 'Play');
  if (play.dataset.icon !== String(active)) {
    play.dataset.icon = String(active);
    play.replaceChildren(icon(active ? 'pause' : 'play'));
  }

  const item = current();
  const waiting = state?.queue.length ? 'Queue ready' : 'Nothing queued';
  setText($('now-title'), item ? item.title : waiting);
  $('now-title').title = item ? item.title : '';
  const artist = item ? item.artist : '';
  setText($('now-artist'), state?.state === 'loading' ? `Loading… ${artist}` : artist);
  setCover($('now-art'), item ? item.albumId || item.id : '');
  const art = $('now-art');
  if (item?.albumId) {
    art.href = `#/album/${encodeURIComponent(item.albumId)}`;
    art.setAttribute('aria-label', 'Show the album');
  } else {
    art.removeAttribute('href');
    art.removeAttribute('aria-label');
  }

  const duration = state?.duration || 0;
  $('dur').textContent = time(duration);
  if (!seeking) {
    seek.max = duration || 1;
    seek.value = state?.position || 0;
    showPosition(state?.position || 0);
  }
  gate(seek, seekReason());

  if (!dragging && !sending) {
    volume.value = state?.volume ?? 0;
    $('vol-num').textContent = state?.volume ?? '';
  }
  gate(volume, volumeReason());
}

$('prev').addEventListener('click', (e) => press(e.currentTarget, '/api/control', { action: 'previous' }));
$('next').addEventListener('click', (e) => press(e.currentTarget, '/api/control', { action: 'next' }));
$('stop').addEventListener('click', (e) => press(e.currentTarget, '/api/control', { action: 'stop' }));
$('play').addEventListener('click', (e) => {
  const active = state.state === 'playing' || state.state === 'loading';
  press(e.currentTarget, '/api/control', { action: active ? 'pause' : 'play' });
});
$('dismiss').addEventListener('click', () => {
  dismissed = state.error;
  render();
  $('view').focus({ preventScroll: true });
});

// A range input ignores aria-disabled, so refuse its input by hand.
function guard(input, reason) {
  const refuse = (event) => {
    if (input.getAttribute('aria-disabled') !== 'true') return false;
    if (event.type !== 'keydown' || /^(Arrow|Page|Home|End)/.test(event.key)) {
      event.preventDefault();
      toast(reason());
    }
    return true;
  };
  input.addEventListener('pointerdown', refuse);
  input.addEventListener('keydown', refuse);
  return refuse;
}

const refuseSeek = guard(seek, seekReason);
const refuseVolume = guard(volume, volumeReason);

seek.addEventListener('input', (e) => {
  if (refuseSeek(e)) return render();
  seeking = true;
  showPosition(Number(seek.value));
});
seek.addEventListener('change', async (e) => {
  seeking = false;
  if (refuseSeek(e)) return render();
  await command('/api/seek', { position: Number(seek.value) });
});

// One request at a time, at most 5 a second, and always the last value.
async function sendVolume() {
  if (sending) return;
  sending = true;
  let last;
  while (wanted !== null) {
    const value = wanted;
    wanted = null;
    if (value === last) continue;
    last = value;
    const started = Date.now();
    if (!await command('/api/volume', { volume: value })) wanted = null;
    await new Promise((done) => setTimeout(done, 200 - (Date.now() - started)));
  }
  sending = false;
  render();
}

function volumeInput(event) {
  if (refuseVolume(event)) return render();
  dragging = event.type === 'input';
  wanted = Number(volume.value);
  $('vol-num').textContent = volume.value;
  sendVolume();
}
volume.addEventListener('input', volumeInput);
volume.addEventListener('change', volumeInput);

// A drag that ends where it began fires no change event.
for (const type of ['pointerup', 'pointercancel', 'blur']) {
  seek.addEventListener(type, () => setTimeout(() => { seeking = false; }));
  volume.addEventListener(type, () => setTimeout(() => { dragging = false; }));
}

onState(render);
render();
