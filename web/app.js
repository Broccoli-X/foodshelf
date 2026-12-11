'use strict';

const $ = (selector) => document.querySelector(selector);
const labels = { days: '天', months: '个月', years: '年' };
const filterLabels = { expired: '已过期', soon: '7 天内到期', later: '7 天后到期' };
const imageTypes = new Set(['image/jpeg', 'image/png', 'image/webp']);
const state = { items: [], filter: null, done: false, ready: false };
let pickedPhotos = [];
let detailItem = null;
let detailController = null;
let detailUrls = [];
let saving = false;
let consuming = false;
let loadGeneration = 0;
let toastTimeout;
let lastDay = '';

function el(tag, className, text) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text !== undefined) element.textContent = text;
  return element;
}

function icon(name, className) {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('aria-hidden', 'true');
  if (className) svg.setAttribute('class', className);
  const use = document.createElementNS(svg.namespaceURI, 'use');
  use.setAttribute('href', './icons.svg#' + name);
  svg.append(use);
  return svg;
}

function localDay() {
  return new Intl.DateTimeFormat('sv-SE', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date());
}

function parseDay(iso) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(iso)) return null;
  const date = new Date(iso + 'T00:00:00.000Z');
  return Number.isFinite(date.valueOf()) && date.toISOString().slice(0, 10) === iso ? date : null;
}

function expiryFrom(production, life, unit) {
  const d = parseDay(production);
  if (!d || !Number.isInteger(life) || life < 1 || life > 9999 || !Object.hasOwn(labels, unit)) return null;
  if (unit === 'days') {
    d.setUTCDate(d.getUTCDate() + life);
  } else {
    const originalDay = d.getUTCDate();
    d.setUTCDate(1);
    d.setUTCMonth(d.getUTCMonth() + (unit === 'years' ? life * 12 : life));
    const last = new Date(d);
    last.setUTCMonth(last.getUTCMonth() + 1, 0);
    d.setUTCDate(Math.min(originalDay, last.getUTCDate()));
  }
  if (d.getUTCFullYear() > 9999) return null;
  return d.toISOString().slice(0, 10);
}

function dayLabel(iso) {
  const date = parseDay(iso);
  if (!date) return '—';
  return date.getUTCFullYear() + ' 年 ' + (date.getUTCMonth() + 1) + ' 月 ' + date.getUTCDate() + ' 日';
}

function statusOf(item, today) {
  if (item.consumed) return { kind: 'done', label: '已吃完' };
  const days = (parseDay(item.expiryDate) - parseDay(today)) / 86400000;
  if (days < 0) return { kind: 'expired', label: '过期 ' + Math.abs(days) + ' 天' };
  if (days === 0) return { kind: 'soon', label: '今天到期' };
  if (days <= 7) return { kind: 'soon', label: '剩 ' + days + ' 天' };
  return { kind: 'later', label: '剩 ' + days + ' 天' };
}

function makePill(status) {
  return el('span', 'pill ' + status.kind, status.label);
}

async function api(path, options) {
  if (typeof window.foodAPI !== 'function') throw new Error('应用连接组件未加载，请重新打开应用。');
  const response = await window.foodAPI(path, options);
  if (!response.ok) {
    let message = '';
    try { const data = await response.json(); message = data.error || data.message || ''; } catch { /* HTTP error without JSON */ }
    throw new Error(typeof message === 'string' && message ? message : '请求失败（' + response.status + '）');
  }
  return response;
}

function explain(error) {
  return error instanceof TypeError ? '连接失败，请检查 NAS 连接后重试。' : error.message || '操作失败，请重试。';
}

function showError(node, message) {
  node.textContent = message || '';
  node.hidden = !message;
}

function toast(message) {
  const node = $('#toast');
  clearTimeout(toastTimeout);
  node.textContent = message;
  node.hidden = false;
  toastTimeout = setTimeout(() => { node.hidden = true; }, 2800);
}

function buildRow(item, today) {
  const button = el('button', 'food-row');
  button.type = 'button';
  const label = el('span', 'row-name');
  const glyph = el('span', 'row-icon');
  glyph.append(icon('jar'));
  const meta = el('span', 'row-text');
  meta.append(el('strong', '', item.name), el('small', '', item.productionDate + ' 生产 · ' + item.shelfLife + ' ' + labels[item.unit]));
  label.append(glyph, meta);
  button.append(label, el('span', 'row-date', item.expiryDate), makePill(statusOf(item, today)), icon('right', 'row-chevron'));
  button.addEventListener('click', () => openDetail(item));
  return button;
}

function setView(done, filter = null) {
  state.done = done;
  state.filter = filter;
  render();
}

function render() {
  const today = localDay();
  lastDay = today;
  $('#today').textContent = new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: 'long', day: 'numeric', weekday: 'short' }).format(new Date());
  const counts = { expired: 0, soon: 0, later: 0 };
  const matching = [];
  for (const item of state.items) {
    const status = statusOf(item, today);
    if (!item.consumed) counts[status.kind]++;
    if (item.consumed === state.done && (!state.filter || status.kind === state.filter)) matching.push(item);
  }
  for (const [kind, count] of Object.entries(counts)) {
    $('#' + kind + '-count').textContent = state.ready ? String(count) : '—';
    const btn = $('.metric[data-filter="' + kind + '"]');
    btn.setAttribute('aria-pressed', String(state.filter === kind));
    btn.setAttribute('aria-label', filterLabels[kind] + (state.ready ? '，' + count + ' 批' : ''));
  }
  $('#active-tab').setAttribute('aria-pressed', String(!state.done));
  $('#done-tab').setAttribute('aria-pressed', String(state.done));
  $('#filter-label').hidden = !state.filter;
  $('#filter-label').textContent = state.filter ? filterLabels[state.filter] : '';
  matching.sort((a,b) => a.expiryDate.localeCompare(b.expiryDate) || b.createdAt.localeCompare(a.createdAt));
  const list = $('#list');
  list.replaceChildren(...matching.map(item => buildRow(item, today)));
  $('#empty').hidden = !state.ready || matching.length > 0;
  if (!$('#empty').hidden) {
    $('#empty-title').textContent = state.filter ? '暂无' + filterLabels[state.filter] + '食品' : state.done ? '还没有已吃完的食品' : '还没有在库食品';
    $('#empty-copy').textContent = state.filter ? '可以返回在库清单查看其他食品。' : state.done ? '在食品详情中标记吃完后，会显示在这里。' : '添加第一件食品，开始记录保质期。';
    $('#empty-action').textContent = state.done || state.filter ? '查看在库清单' : '新增食品';
  }
}

async function loadItems() {
  const generation = ++loadGeneration;
  $('#list').setAttribute('aria-busy', 'true');
  try {
    const response = await api('api/items');
    const data = await response.json();
    if (generation !== loadGeneration) return;
    if (!Array.isArray(data.items)) throw new Error('食品清单数据格式异常，请重试。');
    state.items = data.items;
    state.ready = true;
    $('#network-error').hidden = true;
    render();
  } catch (error) {
    if (generation !== loadGeneration) return;
    $('#network-error').hidden = false;
    $('#network-message').textContent = explain(error);
  } finally {
    if (generation === loadGeneration) $('#list').setAttribute('aria-busy', 'false');
  }
}

function applyItem(item) {
  loadGeneration++;
  $('#list').setAttribute('aria-busy', 'false');
  $('#network-error').hidden = true;
  const index = state.items.findIndex(existing => existing.id === item.id);
  if (index < 0) state.items.push(item);
  else state.items[index] = item;
  if (!state.ready) void loadItems();
  render();
}

function openAdd() {
  const form = $('#add-form');
  form.reset();
  for (const i of form.querySelectorAll('[aria-invalid]')) i.removeAttribute('aria-invalid');
  showError($('#form-error'), '');
  renderPhotos();
  updatePreview();
  $('#add-dialog').showModal();
  $('#food-name').focus();
}

function clearPicked() {
  for (const photo of pickedPhotos) URL.revokeObjectURL(photo.url);
  pickedPhotos = [];
}

function renderPhotos() {
  const list = $('#photo-list');
  for (const existing of list.querySelectorAll('.thumb')) existing.remove();
  const add = $('#photo-add');
  for (const [index, photo] of pickedPhotos.entries()) {
    const wrapper = el('span', 'thumb');
    const img = el('img');
    img.src = photo.url;
    img.alt = '待上传照片 ' + (index + 1);
    const remove = el('button');
    remove.type = 'button';
    remove.disabled = saving;
    remove.setAttribute('aria-label', '移除照片 ' + (index + 1));
    remove.append(icon('x'));
    remove.addEventListener('click', () => {
      URL.revokeObjectURL(photo.url);
      pickedPhotos.splice(index, 1);
      renderPhotos();
      showError($('#form-error'), '');
    });
    wrapper.append(img, remove);
    list.insertBefore(wrapper, add);
  }
  add.hidden = pickedPhotos.length >= 2;
  $('#photo-count').textContent = pickedPhotos.length + ' / 2';
}

function choosePhotos(event) {
  const files = Array.from(event.target.files);
  event.target.value = '';
  if (!files.length) return;
  const problem = pickedPhotos.length + files.length > 2 ? '最多上传两张照片，请重新选择。'
    : files.some(file => !imageTypes.has(file.type)) ? '支持 JPG、PNG 或 WebP 格式，请重新选择。'
    : files.some(file => file.size === 0 || file.size > 8 * 1024 * 1024) ? '每张照片须大于 0 字节且不超过 8 MB。' : '';
  showError($('#form-error'), problem);
  if (problem) return;
  pickedPhotos.push(...files.map(file => ({ file, url: URL.createObjectURL(file) })));
  renderPhotos();
}

function updatePreview() {
  const expiry = expiryFrom($('#production-date').value, Number($('#shelf-life').value), $('#period-unit').value);
  $('#expiry-preview').hidden = !expiry;
  $('#preview-value').textContent = expiry ? dayLabel(expiry) : '';
}

function invalid(id, message) {
  const input = $(id);
  input.setAttribute('aria-invalid', 'true');
  input.focus();
  showError($('#form-error'), message);
}

function setFormBusy(busy) {
  saving = busy;
  for (const control of $('#add-dialog').querySelectorAll('button,input,select')) control.disabled = busy;
  $('#save').textContent = busy ? '保存中…' : '保存食品';
}

async function submit(event) {
  event.preventDefault();
  if (saving) return;
  const name = $('#food-name').value.trim();
  const production = $('#production-date').value;
  const life = Number($('#shelf-life').value);
  const unit = $('#period-unit').value;
  if (!name || Array.from(name).length > 120) return invalid('#food-name','请输入 1 至 120 个字符的食品名。');
  if (!parseDay(production) || production.startsWith('0000')) return invalid('#production-date','请选择有效的生产日期。');
  if (!Number.isInteger(life) || life < 1 || life > 9999) return invalid('#shelf-life','保质期须为 1 至 9999 之间的整数。');
  if (!expiryFrom(production,life,unit)) return invalid('#shelf-life','到期日期超出可记录范围，请核对保质期。');
  const data = new FormData();
  data.set('name',name);
  data.set('productionDate',production);
  data.set('shelfLife',String(life));
  data.set('unit',unit);
  for (const photo of pickedPhotos) data.append('photos',photo.file);
  showError($('#form-error'), '');
  setFormBusy(true);
  try {
    const response = await api('api/items', { method: 'POST', body: data });
    const { item } = await response.json();
    state.done = false;
    state.filter = null;
    applyItem(item);
    $('#add-dialog').close();
    toast('已添加食品');
  } catch (error) {
    showError($('#form-error'), explain(error));
  } finally { setFormBusy(false); }
}

function clearGallery() {
  detailController?.abort();
  detailController = null;
  for (const url of detailUrls) URL.revokeObjectURL(url);
  detailUrls = [];
  $('#gallery').replaceChildren();
}

async function showPhoto(item, index, button, signal) {
  button.disabled = true;
  button.textContent = '读取中…';
  try {
    const response = await api('api/items/' + encodeURIComponent(item.id) + '/photos/' + index, { signal });
    const blob = await response.blob();
    if (signal.aborted) return;
    const url = URL.createObjectURL(blob);
    detailUrls.push(url);
    const image = el('img');
    image.alt = '食品照片 ' + (index + 1);
    image.src = url;
    button.replaceChildren(image);
    button.onclick = () => {
      $('#image-title').textContent = item.name + ' · 照片 ' + (index + 1);
      $('#original').src = url;
      $('#original').classList.remove('zoomed');
      $('#zoom').textContent = '查看原始尺寸';
      $('#zoom').setAttribute('aria-pressed','false');
      $('#image-dialog').showModal();
    };
  } catch (error) {
    if (signal.aborted) return;
    button.textContent = '重新加载';
    button.setAttribute('aria-label','重新加载照片 ' + (index + 1));
    button.onclick = () => showPhoto(item,index,button,signal);
  } finally { button.disabled = false; }
}

function openDetail(item) {
  clearGallery();
  detailItem = item;
  detailController = new AbortController();
  $('#item-name').textContent = item.name;
  $('#item-state').replaceChildren(makePill(statusOf(item,localDay())));
  $('#item-production').textContent = dayLabel(item.productionDate);
  $('#item-life').textContent = item.shelfLife + ' ' + labels[item.unit];
  $('#item-expiry').textContent = dayLabel(item.expiryDate);
  $('#consume').textContent = item.consumed ? '恢复到在库' : '标记已吃完';
  showError($('#detail-error'),'');
  $('#detail-photos').hidden = !item.photos.length;
  item.photos.forEach((_,index) => {
    const button = el('button','gallery-image');
    button.type = 'button';
    button.setAttribute('aria-label', '查看照片 ' + (index + 1));
    $('#gallery').append(button);
    void showPhoto(item,index,button,detailController.signal);
  });
  $('#detail-dialog').showModal();
}

async function setConsumed() {
  if (!detailItem || consuming) return;
  consuming = true;
  const next = !detailItem.consumed;
  for (const button of $('#detail-dialog').querySelectorAll('.close-dialog,#consume')) button.disabled = true;
  showError($('#detail-error'),'');
  try {
    const response = await api('api/items/' + encodeURIComponent(detailItem.id) + '/consume', {
      method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({ consumed: next })
    });
    const { item } = await response.json();
    applyItem(item);
    $('#detail-dialog').close();
    toast(next ? '已移至「已吃完」' : '已恢复到在库清单');
  } catch (error) { showError($('#detail-error'),explain(error)); }
  finally {
    consuming = false;
    for (const button of $('#detail-dialog').querySelectorAll('.close-dialog,#consume')) button.disabled = false;
  }
}

$('#add').addEventListener('click',openAdd);
$('#empty-action').addEventListener('click',() => state.done || state.filter ? setView(false) : openAdd());
$('#active-tab').addEventListener('click',() => setView(false));
$('#done-tab').addEventListener('click',() => setView(true));
for (const button of document.querySelectorAll('[data-filter]')) {
  button.addEventListener('click',() => setView(false,state.filter === button.dataset.filter ? null : button.dataset.filter));
}
for (const button of document.querySelectorAll('.close-dialog')) {
  button.addEventListener('click',() => button.closest('dialog').close());
}
$('#add-dialog').addEventListener('cancel',e => { if (saving) e.preventDefault(); });
$('#detail-dialog').addEventListener('cancel',e => { if (consuming) e.preventDefault(); });
$('#add-dialog').addEventListener('close',clearPicked);
$('#detail-dialog').addEventListener('close',() => { detailItem = null; clearGallery(); });
$('#image-dialog').addEventListener('close',() => $('#original').removeAttribute('src'));
$('#zoom').addEventListener('click',() => {
  const enlarged = $('#original').classList.toggle('zoomed');
  $('#zoom').setAttribute('aria-pressed',String(enlarged));
  $('#zoom').textContent = enlarged ? '适应窗口' : '查看原始尺寸';
});
$('#photo-add').addEventListener('click',() => $('#photo-picker').click());
$('#photo-picker').addEventListener('change',choosePhotos);
$('#add-form').addEventListener('input',e => { e.target.removeAttribute('aria-invalid'); updatePreview(); });
$('#add-form').addEventListener('submit',submit);
$('#consume').addEventListener('click',setConsumed);
$('#retry').addEventListener('click',loadItems);
document.addEventListener('visibilitychange',() => {
  if (document.visibilityState === 'visible') { render(); void loadItems(); }
});
setInterval(() => { if (localDay() !== lastDay) render(); },60000);
render();
void loadItems();
