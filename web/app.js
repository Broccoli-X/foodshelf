'use strict';

const $ = (selector) => document.querySelector(selector);
const labels = { days: '天', months: '个月', years: '年' };
const filterLabels = { expired: '已过期', soon: '7 天内到期', later: '7 天后到期', undated: '无有效期' };
const imageTypes = new Set(['image/jpeg', 'image/png', 'image/webp']);
const uncategorized = 'uncategorized';
const state = { items: [], categories: [], category: '', source: '', query: '', filter: null, done: false, ready: false };
let pickedPhotos = [];
let formItem = null;
let formController = null;
let renamingCategory = null;
let savingCategory = false;
let detailItem = null;
let detailController = null;
let detailUrls = [];
let saving = false;
const consuming = new Set();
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
  if (!item.expiryDate) {
    const age = (parseDay(today) - parseDay(item.productionDate)) / 86400000;
    return { kind: 'undated', label: age < 0 ? '距生产日期 ' + Math.abs(age) + ' 天' : '已存在 ' + age + ' 天' };
  }
  const days = (parseDay(item.expiryDate) - parseDay(today)) / 86400000;
  if (days < 0) return { kind: 'expired', label: '过期 ' + Math.abs(days) + ' 天' };
  if (days === 0) return { kind: 'soon', label: '今天到期' };
  if (days <= 7) return { kind: 'soon', label: '剩 ' + days + ' 天' };
  return { kind: 'later', label: '剩 ' + days + ' 天' };
}

function makePill(status) {
  return el('span', 'pill ' + status.kind, status.label);
}

function usedPercent(item) {
  return item.usedPercent ?? (item.consumed ? 100 : 0);
}

async function api(path, options) {
  if (typeof window.foodAPI !== 'function') throw new Error('应用连接组件未加载，请重新打开应用。');
  const response = await window.foodAPI(path, options);
  if (!response.ok) {
    let message = '';
    try { const data = await response.json(); message = data.error || data.message || ''; } catch { /* HTTP error without JSON */ }
    const error = new Error(typeof message === 'string' && message ? message : '请求失败（' + response.status + '）');
    error.status = response.status;
    throw error;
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

function categoryName(id) {
  return state.categories.find(category => category.id === id)?.name || '未分类';
}

function syncCategoryOptions() {
  const field = $('#item-category');
  const selected = field.value || uncategorized;
  const options = () => state.categories.map(category => new Option(category.name, category.id));
  field.replaceChildren(...options());
  field.value = selected;
  $('#category-filter').replaceChildren(new Option('全部分类',''), ...options());
  $('#category-filter').value = state.category;
}

function syncSourceOptions() {
  const sources = new Set(['盒马','山姆','超市','老家']);
  for (const item of state.items) if (item.source) sources.add(item.source);
  if (state.source.startsWith('source:')) sources.add(state.source.slice(7));
  $('#source-options').replaceChildren(...Array.from(sources, source => new Option(source,source)));
  const options = [new Option('全部来源',''), new Option('未填来源','none')];
  for (const source of sources) options.push(new Option(source,'source:' + source));
  $('#source-filter').replaceChildren(...options);
  $('#source-filter').value = state.source;
}

function matchesQuery(item) {
  return item.name.toLowerCase().includes(state.query) || (item.source || '').toLowerCase().includes(state.query);
}

function buildRow(item, today) {
  const row = el('div', 'food-row');
  const button = el('button', 'row-open');
  button.type = 'button';
  const label = el('span', 'row-name');
  const glyph = el('span', 'row-icon');
  glyph.append(icon('jar'));
  const meta = el('span', 'row-text');
  const category = categoryName(item.categoryId);
  const life = item.shelfLife ? ' · ' + item.shelfLife + ' ' + labels[item.unit] : '';
  const origin = item.source ? ' · ' + item.source : '';
  meta.append(el('strong', '', item.name), el('small', '', category + origin + ' · ' + item.productionDate + ' 生产' + life));
  const usage = el('span', 'row-usage');
  const bar = el('progress');
  bar.max = 100;
  bar.value = usedPercent(item);
  bar.setAttribute('aria-hidden','true');
  usage.append(bar, el('span', '', '已用 ' + bar.value + '%'));
  meta.append(usage);
  label.append(glyph, meta);
  const amount = el('span', 'row-price', item.purchaseAmount ? '¥' + item.purchaseAmount : '—');
  amount.setAttribute('aria-label', '购入金额' + (item.purchaseAmount ? item.purchaseAmount + '元' : '未填写'));
  button.append(label, el('span', 'row-date', item.expiryDate || '无有效期'), amount, makePill(statusOf(item, today)));
  button.addEventListener('click', () => openDetail(item));
  const action = el('button', 'row-action', item.consumed ? '恢复' : '用完');
  action.type = 'button';
  action.setAttribute('aria-label', (item.consumed ? '恢复' : '用完') + '「' + item.name + '」');
  action.addEventListener('click', () => saveUsage(item, { consumed: !item.consumed }));
  button.disabled = action.disabled = consuming.has(item.id);
  row.append(button,action);
  return row;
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
  const counts = { expired: 0, soon: 0, later: 0, undated: 0 };
  const matching = [];
  for (const item of state.items) {
    if (item.consumed !== state.done || !matchesQuery(item)) continue;
    if (state.category && (item.categoryId || uncategorized) !== state.category) continue;
    if (state.source && state.source !== (item.source ? 'source:' + item.source : 'none')) continue;
    const status = statusOf(item, today);
    counts[status.kind]++;
    if (!state.filter || status.kind === state.filter) matching.push(item);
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
  matching.sort((a,b) => Number(!a.expiryDate) - Number(!b.expiryDate) || (a.expiryDate || '').localeCompare(b.expiryDate || '') || b.createdAt.localeCompare(a.createdAt));
  const list = $('#list');
  list.replaceChildren(...matching.map(item => buildRow(item, today)));
  $('#empty').hidden = !state.ready || matching.length > 0;
  if (!$('#empty').hidden) {
    const filtered = state.category || state.source || state.filter || state.query;
    $('#empty-title').textContent = filtered ? '没有符合条件的物品' : state.done ? '还没有已用完的物品' : '还没有在库物品';
    $('#empty-copy').textContent = filtered ? '可清除筛选查看其他物品。' : state.done ? '在清单里点「用完」后，物品会显示在这里。' : '添加第一件物品，开始记录。';
    $('#empty-action').textContent = filtered ? '清除筛选' : state.done ? '查看在库清单' : '新增物品';
  }
}

async function loadItems() {
  const generation = ++loadGeneration;
  $('#list').setAttribute('aria-busy', 'true');
  try {
    const [data, catalog] = await Promise.all(['api/items','api/categories'].map(async path => (await api(path)).json()));
    if (generation !== loadGeneration) return;
    if (!Array.isArray(data.items) || !Array.isArray(catalog.categories)) throw new Error('清单数据格式异常，请重试。');
    state.items = data.items;
    state.categories = catalog.categories;
    syncSourceOptions();
    syncCategoryOptions();
    if ($('#categories-dialog').open) renderCategoryList();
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
  syncSourceOptions();
  if (!state.ready) void loadItems();
  render();
}

function openForm(item = null) {
  clearPicked();
  formItem = item;
  const form = $('#add-form');
  form.reset();
  $('#add-title').textContent = item ? '编辑物品' : '新增物品';
  $('#save').textContent = item ? '保存修改' : '保存物品';
  $('#item-category').value = item?.categoryId || uncategorized;
  $('#production-date').value = item?.productionDate || localDay();
  if (item) {
    $('#food-name').value = item.name;
    $('#shelf-life').value = item.shelfLife || '';
    $('#period-unit').value = item.unit || 'days';
    $('#purchase-amount').value = item.purchaseAmount || '';
    $('#item-source').value = item.source || '';
    formController = new AbortController();
    pickedPhotos = item.photos.map((path, index) => ({ path, index, url: '' }));
    for (const photo of pickedPhotos) void loadFormPhoto(photo, formController.signal);
  }
  for (const i of form.querySelectorAll('[aria-invalid]')) i.removeAttribute('aria-invalid');
  showError($('#form-error'), '');
  renderPhotos();
  updatePreview();
  $('#add-dialog').showModal();
  $('#food-name').focus();
}

function clearPicked() {
  formController?.abort();
  formController = null;
  for (const photo of pickedPhotos) if (photo.url) URL.revokeObjectURL(photo.url);
  pickedPhotos = [];
}

async function loadFormPhoto(photo, signal) {
  try {
    const response = await api(photo.path, { signal });
    const blob = await response.blob();
    if (signal.aborted || !pickedPhotos.includes(photo)) return;
    photo.url = URL.createObjectURL(blob);
  } catch {
    if (signal.aborted || !pickedPhotos.includes(photo)) return;
    photo.failed = true;
  }
  renderPhotos();
}

function renderPhotos() {
  const list = $('#photo-list');
  for (const existing of list.querySelectorAll('.thumb')) existing.remove();
  const add = $('#photo-add');
  for (const [index, photo] of pickedPhotos.entries()) {
    const wrapper = el('span', 'thumb');
    if (photo.url) {
      const img = el('img');
      img.src = photo.url;
      img.alt = '照片 ' + (index + 1);
      wrapper.append(img);
    } else {
      wrapper.append(el('span', 'thumb-label', photo.failed ? '原有照片 ' + (index + 1) : '读取中…'));
    }
    const remove = el('button');
    remove.type = 'button';
    remove.disabled = saving;
    remove.setAttribute('aria-label', '移除照片 ' + (index + 1));
    remove.append(icon('x'));
    remove.addEventListener('click', () => {
      if (photo.url) URL.revokeObjectURL(photo.url);
      pickedPhotos.splice(index, 1);
      renderPhotos();
      showError($('#form-error'), '');
    });
    wrapper.append(remove);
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
  $('#save').textContent = busy ? '保存中…' : formItem ? '保存修改' : '保存物品';
}

async function submit(event) {
  event.preventDefault();
  if (saving) return;
  const name = $('#food-name').value.trim();
  const production = $('#production-date').value;
  const lifeInput = $('#shelf-life');
  const life = lifeInput.value ? Number(lifeInput.value) : null;
  const unit = $('#period-unit').value;
  const amount = $('#purchase-amount').value.trim();
  const source = $('#item-source').value;
  if (!name || Array.from(name).length > 120) return invalid('#food-name','请输入 1 至 120 个字符的物品名。');
  if (!parseDay(production) || production.startsWith('0000')) return invalid('#production-date','请选择有效的生产日期。');
  if (lifeInput.validity.badInput || (life !== null && (!Number.isInteger(life) || life < 1 || life > 9999))) return invalid('#shelf-life','保质期须为 1 至 9999 之间的整数，也可以留空。');
  if (life !== null && !expiryFrom(production,life,unit)) return invalid('#shelf-life','到期日期超出可记录范围，请核对保质期。');
  if (amount && !/^(?:\d+(?:\.\d{0,2})?|\.\d{1,2})$/.test(amount)) return invalid('#purchase-amount','请输入非负金额，最多保留两位小数。');
  const data = new FormData();
  if (Array.from(source.trim()).length > 80) return invalid('#item-source','来源最多可填写 80 个字符。');
  data.set('source', source);
  data.set('name',name);
  data.set('productionDate',production);
  data.set('shelfLife', life === null ? '' : String(life));
  data.set('unit', life === null ? '' : unit);
  const [whole, cents = ''] = amount.split('.');
  data.set('purchaseAmount', amount ? (whole.replace(/^0+(?=\d)/,'') || '0') + '.' + cents.padEnd(2,'0') : '');
  data.set('categoryId', $('#item-category').value || uncategorized);
  if (formItem) {
    data.set('revision', String(formItem.revision || 0));
    data.set('keepPhotos', JSON.stringify(pickedPhotos.filter(photo => !photo.file).map(photo => photo.index)));
  }
  for (const photo of pickedPhotos) if (photo.file) data.append('photos',photo.file);
  showError($('#form-error'), '');
  setFormBusy(true);
  try {
    const path = formItem ? 'api/items/' + encodeURIComponent(formItem.id) : 'api/items';
    const response = await api(path, { method: formItem ? 'PUT' : 'POST', body: data });
    const { item } = await response.json();
    if (!formItem) {
      state.done = false;
      state.filter = null;
      if (state.source && state.source !== (item.source ? 'source:' + item.source : 'none')) state.source = '';
      if (!matchesQuery(item)) {
        state.query = '';
        $('#name-search').value = '';
      }
      if (state.category && state.category !== item.categoryId) {
        state.category = '';
        $('#category-filter').value = '';
      }
    }
    applyItem(item);
    $('#add-dialog').close();
    toast(formItem ? '修改已保存' : '已添加物品');
  } catch (error) {
    if (formItem && error.status === 409) {
      showError($('#form-error'), '这条记录已更新。请取消编辑，重新打开物品后再修改。');
      void loadItems();
    } else showError($('#form-error'), explain(error));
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
    const response = await api(item.photos[index], { signal });
    const blob = await response.blob();
    if (signal.aborted) return;
    const url = URL.createObjectURL(blob);
    detailUrls.push(url);
    const image = el('img');
    image.alt = '物品照片 ' + (index + 1);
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

function updateDetailUsage(item) {
  const status = item.consumed ? { kind: 'done', label: '已用完' }
    : item.expiryDate ? statusOf(item,localDay()) : { kind: 'undated', label: '无有效期' };
  $('#item-state').replaceChildren(makePill(status));
  $('#consume').textContent = item.consumed ? '恢复到在库' : '标记已用完';
  $('#used-percent').value = usedPercent(item);
}

function openDetail(item) {
  clearGallery();
  detailItem = item;
  detailController = new AbortController();
  $('#item-name').textContent = item.name;
  $('#detail-category').textContent = categoryName(item.categoryId);
  $('#detail-source').textContent = item.source || '未填写';
  updateDetailUsage(item);
  $('#progress-feedback').hidden = true;
  $('#used-percent').removeAttribute('aria-invalid');
  $('#item-production').textContent = dayLabel(item.productionDate);
  $('#item-life').textContent = item.shelfLife ? item.shelfLife + ' ' + labels[item.unit] : '未填写';
  $('#expiry-label').textContent = item.expiryDate ? '到期日期' : '存放时间';
  $('#item-expiry').textContent = item.expiryDate ? dayLabel(item.expiryDate) : statusOf(item,localDay()).label;
  $('#item-price').textContent = item.purchaseAmount ? '¥' + item.purchaseAmount : '未填写';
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

async function saveUsage(target, change) {
  if (!target || consuming.has(target.id)) return;
  consuming.add(target.id);
  const inDetail = detailItem?.id === target.id && $('#detail-dialog').open;
  const controls = inDetail ? $('#detail-dialog').querySelectorAll('.close-dialog,#edit,#consume,#progress-form button,#used-percent') : [];
  for (const control of controls) control.disabled = true;
  if (inDetail) {
    showError($('#detail-error'),'');
    $('#progress-feedback').hidden = true;
  }
  render();
  try {
    const response = await api('api/items/' + encodeURIComponent(target.id) + '/consume', {
      method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(change)
    });
    const { item } = await response.json();
    applyItem(item);
    if (inDetail && change.usedPercent !== undefined) {
      detailItem = item;
      updateDetailUsage(item);
      const feedback = $('#progress-feedback');
      feedback.textContent = '已保存，已用 ' + usedPercent(item) + '%。';
      feedback.hidden = false;
    } else {
      if (inDetail) $('#detail-dialog').close();
      toast(item.consumed ? '已移至「已用完」' : '已恢复到在库清单');
    }
  } catch (error) {
    if (inDetail) showError($('#detail-error'),explain(error));
    else toast(explain(error));
  } finally {
    consuming.delete(target.id);
    for (const control of controls) control.disabled = false;
    render();
  }
}

function setCategoryEditor(category = null) {
  renamingCategory = category;
  $('#category-name-label').textContent = category ? '修改分类名称' : '新增分类';
  $('#category-name').value = category?.name || '';
  $('#save-category').textContent = category ? '保存' : '添加';
  $('#reset-category').hidden = !category;
  showError($('#category-error'), '');
}

function renderCategoryList() {
  const list = $('#category-list');
  list.replaceChildren();
  for (const category of state.categories) {
    const row = el('li');
    row.append(el('span', '', category.name));
    if (category.id === uncategorized) {
      row.append(el('small', '', '默认'));
    } else {
      const rename = el('button', 'text-button', '改名');
      rename.type = 'button';
      rename.disabled = savingCategory;
      rename.setAttribute('aria-label', '为' + category.name + '改名');
      rename.addEventListener('click', () => {
        setCategoryEditor(category);
        $('#category-name').focus();
        $('#category-name').select();
      });
      row.append(rename);
    }
    list.append(row);
  }
}

async function saveCategory(event) {
  event.preventDefault();
  if (savingCategory) return;
  const name = $('#category-name').value.trim();
  if (!name || Array.from(name).length > 40) {
    showError($('#category-error'), '请输入 1 至 40 个字符的分类名称。');
    $('#category-name').focus();
    return;
  }
  const path = renamingCategory ? 'api/categories/' + encodeURIComponent(renamingCategory.id) : 'api/categories';
  savingCategory = true;
  for (const control of $('#categories-dialog').querySelectorAll('input,button')) control.disabled = true;
  try {
    const response = await api(path, {
      method: renamingCategory ? 'PUT' : 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name })
    });
    const { category } = await response.json();
    loadGeneration++;
    $('#list').setAttribute('aria-busy','false');
    const index = state.categories.findIndex(entry => entry.id === category.id);
    if (index === -1) state.categories.push(category);
    else state.categories[index] = category;
    syncCategoryOptions();
    if (!renamingCategory && $('#add-dialog').open) $('#item-category').value = category.id;
    setCategoryEditor();
    renderCategoryList();
    render();
    if (!state.ready) void loadItems();
  } catch (error) {
    showError($('#category-error'), explain(error));
  } finally {
    savingCategory = false;
    for (const control of $('#categories-dialog').querySelectorAll('input,button')) control.disabled = false;
  }
}

$('#add').addEventListener('click',() => openForm());
$('#empty-action').addEventListener('click',() => {
  if (state.category || state.source || state.filter || state.query) {
    state.category = '';
    state.source = '';
    $('#source-filter').value = '';
    state.query = '';
    $('#name-search').value = '';
    $('#category-filter').value = '';
    setView(state.done);
  } else if (state.done) setView(false);
  else openForm();
});
$('#category-filter').addEventListener('change', event => {
  state.category = event.target.value;
  render();
});
$('#name-search').addEventListener('input', event => {
  state.query = event.target.value.trim().toLowerCase();
  render();
});
$('#source-filter').addEventListener('change', event => {
  state.source = event.target.value;
  render();
});
for (const button of document.querySelectorAll('.manage-categories')) {
  button.addEventListener('click', () => {
    setCategoryEditor();
    renderCategoryList();
    $('#categories-dialog').showModal();
    $('#category-name').focus();
  });
}
$('#category-form').addEventListener('submit', saveCategory);
$('#reset-category').addEventListener('click', () => {
  setCategoryEditor();
  $('#category-name').focus();
});
$('#categories-dialog').addEventListener('cancel', e => { if (savingCategory) e.preventDefault(); });
$('#edit').addEventListener('click', () => {
  const item = detailItem;
  $('#detail-dialog').close();
  openForm(item);
});
$('#active-tab').addEventListener('click',() => setView(false,state.filter));
$('#done-tab').addEventListener('click',() => setView(true,state.filter));
for (const button of document.querySelectorAll('[data-filter]')) {
  button.addEventListener('click',() => setView(state.done,state.filter === button.dataset.filter ? null : button.dataset.filter));
}
for (const button of document.querySelectorAll('.close-dialog')) {
  button.addEventListener('click',() => button.closest('dialog').close());
}
$('#add-dialog').addEventListener('cancel',e => { if (saving) e.preventDefault(); });
$('#detail-dialog').addEventListener('cancel',e => { if (consuming.has(detailItem?.id)) e.preventDefault(); });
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
$('#consume').addEventListener('click',() => saveUsage(detailItem, { consumed: !detailItem.consumed }));
$('#progress-form').addEventListener('submit', event => {
  event.preventDefault();
  const input = $('#used-percent');
  const value = input.valueAsNumber;
  if (!Number.isInteger(value) || value < 0 || value > 100) {
    $('#progress-feedback').hidden = true;
    input.setAttribute('aria-invalid','true');
    showError($('#detail-error'),'使用进度须为 0 至 100 的整数。');
    input.focus();
    return;
  }
  input.removeAttribute('aria-invalid');
  void saveUsage(detailItem, { usedPercent: value });
});
$('#used-percent').addEventListener('input', event => {
  event.target.removeAttribute('aria-invalid');
  $('#progress-feedback').hidden = true;
  showError($('#detail-error'),'');
});
$('#retry').addEventListener('click',loadItems);
document.addEventListener('visibilitychange',() => {
  if (document.visibilityState === 'visible') { render(); void loadItems(); }
});
setInterval(() => { if (localDay() !== lastDay) render(); },60000);
$('.reminder-note').hidden = window.foodNasReminders === false;
render();
void loadItems();
