/* =====================================================================
   Varmail 万脉邮箱 — 前端逻辑（原生 JS，无框架）
   ===================================================================== */
'use strict';

/* ---------------- 全局状态 ---------------- */

// 侧栏账号折叠状态持久化（localStorage）
function loadCollapsedAccs() {
  try {
    return new Set(JSON.parse(localStorage.getItem('varmail_collapsed_accs') || '[]'));
  } catch (_) { return new Set(); }
}
function saveCollapsedAccs() {
  try {
    localStorage.setItem('varmail_collapsed_accs', JSON.stringify([...state.collapsedAccs]));
  } catch (_) { /* 忽略 */ }
}

// 上次选中的账号与文件夹持久化（刷新后恢复）
function saveLastView(accountId, view) {
  try {
    localStorage.setItem('varmail_last_view', JSON.stringify({ accountId, view }));
  } catch (_) { /* 忽略 */ }
}
function loadLastView() {
  try {
    return JSON.parse(localStorage.getItem('varmail_last_view') || 'null');
  } catch (_) { return null; }
}

// 上次打开的邮件持久化（刷新后恢复邮件详情，按账号隔离）
function saveLastOpen(mailbox, uid, accountId) {
  try {
    localStorage.setItem('varmail_last_open', JSON.stringify({ mailbox, uid, accountId: accountId || 0 }));
  } catch (_) { /* 忽略 */ }
}
function loadLastOpen() {
  try {
    return JSON.parse(localStorage.getItem('varmail_last_open') || 'null');
  } catch (_) { return null; }
}
function clearLastOpen() {
  try {
    localStorage.removeItem('varmail_last_open');
  } catch (_) { /* 忽略 */ }
}

const state = {
  user: null,               // 当前登录的 Varmail 账号
  accounts: [],
  current: null,            // 当前账号
  folders: [],              // 当前账号的文件夹（便捷引用）
  foldersMap: {},           // 所有账号的文件夹 { accountId: [...] }
  collapsedAccs: loadCollapsedAccs(), // 侧栏中折叠的账号 id
  view: { type: 'folder', mailbox: 'INBOX' }, // folder | starred | search
  searchScopes: [],         // 搜索范围：空=全部；元素取 subject/from/to/body/attachment
  messages: [],
  offset: 0,
  hasMore: false,
  loadingMore: false,   // 滚动到底自动加载更多时防并发
  noMoreTipShown: false, // 到底且无更多时的提示只弹一次
  pageSize: 50,
  openKey: null,            // "mailbox uid"
  selected: new Map(),      // key -> { mailbox, uid }
  selectMode: false,        // 列表编辑模式
  composeFiles: [],
  composeMode: 'new',
  composeAccount: null,  // 当前写信窗口选中的发件账号
  popover: null,
  // 联系人
  mode: 'mail',           // mail | contacts
  contacts: [],
  contactOpen: null,
  // 新增：筛选、会话视图、密度、外图拦截、Web 通知、写信增强
  listFilter: '',         // '' | 'unread' | 'attach' | 'flagged'
  threadMode: localStorage.getItem('varmail_thread_mode') === '1',
  threadOrder: localStorage.getItem('varmail_thread_order') === 'desc' ? 'desc' : 'asc',
  density: localStorage.getItem('varmail_density') || 'normal',
  blockExtImg: localStorage.getItem('varmail_block_ext_img') === '1',
  trustedSenders: new Set((() => {
    try { return JSON.parse(localStorage.getItem('varmail_trusted_senders') || '[]'); } catch (_) { return []; }
  })()),
  webNotify: localStorage.getItem('varmail_web_notify') === '1',
  webSound: localStorage.getItem('varmail_web_sound') === '1',
  composeDraftSource: null, // { accountId, mailbox, uid }
  composeDirty: false,
  composeMinimized: false,
  composeAutoTimer: null,
  pendingUndoSend: null,
  currentMessage: null,
  currentThread: null,            // 会话视图下当前打开的往来邮件数组（旧 → 新）
  threadExpanded: new Set(),      // 会话视图中已展开的邮件 msgKey 集合
  threadAllowExtImg: new Set(),   // 会话视图中已允许外图的邮件 msgKey 集合
  threadLoading: new Set(),       // 会话视图中正在按需加载正文的邮件 msgKey 集合
};

/* ---------------- DOM 工具 ---------------- */

const $ = (sel) => document.querySelector(sel);

function el(tag, cls, html) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (html !== undefined) e.innerHTML = html;
  return e;
}

function esc(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

let toastTimer = null;
function toast(msg, type, ms) {
  const t = $('#toast');
  t.textContent = msg;
  t.className = 'toast' + (type ? ' toast-' + type : '');
  clearTimeout(toastTimer);
  // ms=0 表示常驻，直到被下一条提示替换（用于"处理中"提示）
  if (ms === 0) return;
  toastTimer = setTimeout(() => t.classList.add('is-hidden'), ms || 2600);
}

/* ---------------- HTTP ---------------- */

// IMAP 写操作的等待上限：邮箱服务器异常时后端可能挂起 90 秒以上，
// 前端提前中断并提示，避免按钮点了像没反应。
const IMAP_OP_TIMEOUT = 25000;

async function request(method, url, body, timeoutMs) {
  const opt = { method, headers: {} };
  if (body instanceof FormData) {
    opt.body = body; // 浏览器自动设置 multipart boundary
  } else if (body !== undefined) {
    opt.headers['Content-Type'] = 'application/json';
    opt.body = JSON.stringify(body);
  }
  let timer = null;
  if (timeoutMs) {
    const ctl = new AbortController();
    opt.signal = ctl.signal;
    timer = setTimeout(() => ctl.abort(), timeoutMs);
  }
  try {
    const resp = await fetch(url, opt);
    let data = null;
    const ct = resp.headers.get('content-type') || '';
    if (ct.includes('application/json')) data = await resp.json();
    if (resp.status === 401 && !url.startsWith('/api/auth/')) {
      // 会话失效：回到登录页
      state.user = null;
      showAuth();
      throw new Error((data && data.error) || '登录已过期，请重新登录');
    }
    if (!resp.ok) {
      const msg = data && data.error ? data.error : ('请求失败（HTTP ' + resp.status + '）');
      throw new Error(msg);
    }
    return data;
  } catch (e) {
    if (e.name === 'AbortError') {
      throw new Error('邮箱服务器响应超时（' + Math.round(timeoutMs / 1000) +
        ' 秒），操作可能未生效，请检查该邮箱账号的连接后重试');
    }
    throw e;
  } finally {
    if (timer) clearTimeout(timer);
  }
}

const api = {
  get: (u) => request('GET', u),
  post: (u, b, timeoutMs) => request('POST', u, b, timeoutMs),
  put: (u, b) => request('PUT', u, b),
  del: (u, timeoutMs) => request('DELETE', u, undefined, timeoutMs),
};

/* ---------------- 格式化工具 ---------------- */

const pad = (n) => String(n).padStart(2, '0');

function dayStart(d) {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

function fmtListTime(d) {
  const now = new Date();
  if (dayStart(d) === dayStart(now)) return pad(d.getHours()) + ':' + pad(d.getMinutes());
  if (d.getFullYear() === now.getFullYear()) return (d.getMonth() + 1) + '/' + d.getDate();
  return d.getFullYear() + '/' + (d.getMonth() + 1) + '/' + d.getDate();
}

function fmtSepLabel(d) {
  const now = new Date();
  const diffDays = Math.round((dayStart(now) - dayStart(d)) / 86400000);
  if (diffDays === 0) return '今天';
  if (diffDays === 1) return '昨天';
  if (d.getFullYear() === now.getFullYear()) return (d.getMonth() + 1) + '月' + d.getDate() + '日';
  return d.getFullYear() + '年' + (d.getMonth() + 1) + '月' + d.getDate() + '日';
}

const WEEK = ['星期日', '星期一', '星期二', '星期三', '星期四', '星期五', '星期六'];

function fmtFullTime(d) {
  return d.getFullYear() + '年' + (d.getMonth() + 1) + '月' + d.getDate() + '日 ' +
    pad(d.getHours()) + ':' + pad(d.getMinutes()) + ' ' + WEEK[d.getDay()];
}

function fmtSize(n) {
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  if (n < 1024 * 1024 * 1024) return (n / 1048576).toFixed(1) + ' MB';
  return (n / 1073741824).toFixed(2) + ' GB';
}

/* 头像：名字首字 + 稳定的配色 */
function colorOf(s) {
  let h = 0;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) | 0;
  h = Math.abs(h) % 360;
  return { bg: `hsl(${h} 52% 91%)`, fg: `hsl(${h} 48% 31%)` };
}

function avatarHTML(s, sizeCls) {
  const ch = (s || '?').trim().charAt(0).toUpperCase() || '?';
  const c = colorOf(s || '?');
  return `<span class="avatar ${sizeCls || ''}" style="background:${c.bg};color:${c.fg}">${esc(ch)}</span>`;
}

/* 账号主题色：7 个预设（序号 0-6），-1 表示未选择＝按名称哈希自动配色 */
const ACC_COLOR_PRESETS = [0, 35, 80, 140, 200, 260, 330].map((h) => ({
  bg: `hsl(${h} 52% 91%)`, fg: `hsl(${h} 48% 31%)`,
}));

// accColor 返回账号应使用的配色：选了主题色用预设，否则沿用名称哈希。
function accColor(a) {
  if (a && a.color >= 0 && a.color < ACC_COLOR_PRESETS.length) return ACC_COLOR_PRESETS[a.color];
  return colorOf(((a && (a.remark || a.email)) || '?') || '?');
}

// accAvatarHTML 渲染账号头像圆标（与 colorOf 版本同结构，但颜色走账号主题色）。
function accAvatarHTML(a, sizeCls) {
  const s = (a.remark || a.email || '?');
  const ch = s.trim().charAt(0).toUpperCase() || '?';
  const c = accColor(a);
  return `<span class="avatar ${sizeCls || ''}" style="background:${c.bg};color:${c.fg}">${esc(ch)}</span>`;
}

// colorPickerHTML 渲染主题色选择器（自动 + 7 个预设色点）。
// current 为当前序号（-1 = 自动）；accId 用于设置页区分账号，添加表单传 null；ch 为色点内显示的首字。
function colorPickerHTML(current, accId, ch) {
  const accIdAttr = accId != null ? ` data-acc-id="${accId}"` : '';
  const letter = esc(((ch || '邮') + '').trim().charAt(0).toUpperCase() || '邮');
  const dots = ACC_COLOR_PRESETS.map((p, i) =>
    `<button type="button" class="color-dot${i === current ? ' is-active' : ''}" data-color-idx="${i}"${accIdAttr}
      style="background:${p.bg};color:${p.fg}">${letter}</button>`).join('');
  return `<button type="button" class="color-dot is-auto${current === -1 ? ' is-active' : ''}" data-color-idx="-1"${accIdAttr} title="按名称自动配色">自</button>${dots}`;
}

function addrName(m) {
  return (m.fromName && m.fromName.trim()) || (m.fromAddr ? m.fromAddr.split('@')[0] : '(无发件人)');
}

// 邮件唯一键：跨账号搜索时不同账号可能有相同 mailbox+uid，故键中带上账号 ID。
function msgKey(mb, uid, acc) {
  return (acc || (state.current ? state.current.id : 0)) + '|' + mb + ' ' + uid;
}

// 解析 openKey（"acc|mailbox uid" 形式），返回 {acc, mb, uid}。
function parseOpenKey() {
  if (!state.openKey) return null;
  const [accMb, uidStr] = state.openKey.split(' ');
  const bar = accMb.indexOf('|');
  return {
    acc: parseInt(accMb.slice(0, bar), 10),
    mb: accMb.slice(bar + 1),
    uid: parseInt(uidStr, 10),
  };
}

/* =====================================================================
   初始化
   ===================================================================== */

async function init() {
  try {
    state.accounts = await api.get('/api/accounts');
  } catch (e) {
    if (state.user) toast('加载邮箱列表失败：' + e.message, 'error');
    return; // 401 时已自动跳登录页
  }
  if (!state.accounts.length) {
    showWelcome();
  } else {
    const last = loadLastView();
    const accId = last && state.accounts.some(a => a.id === last.accountId)
      ? last.accountId : state.accounts[0].id;
    await enterApp(accId, last ? last.view : null);
  }
  startHealthPolling();
  loadServerVer();
  checkNotifierUpdate();
}

/* ---------------- 认证视图 ---------------- */

async function showAuth() {
  // 关闭所有浮层弹窗，避免退出登录或会话过期后弹窗残留在认证页上方
  document.querySelectorAll('.modal-overlay').forEach((el) => el.classList.add('is-hidden'));
  if (typeof closePopover === 'function') closePopover();
  // 已处于登录/注册页时不重复重置标签页或抢夺光标焦点
  if (!$('#auth').classList.contains('is-hidden')) return;
  let tab = 'login';
  let regDisabled = false;
  try {
    const st = await api.get('/api/auth/status');
    if (st && st.hasUsers === false) tab = 'register';
    if (st && st.registrationDisabled) regDisabled = true;
  } catch (_) {}
  if (!$('#auth').classList.contains('is-hidden')) return;
  $('#tabRegister').classList.toggle('is-hidden', regDisabled);
  if (regDisabled && tab === 'register') tab = 'login';
  switchAuthTab(tab);
  $('#app').classList.add('is-hidden');
  $('#welcome').classList.add('is-hidden');
  $('#auth').classList.remove('is-hidden');
  $('#loginError').classList.add('is-hidden');
  $('#registerError').classList.add('is-hidden');
  setAuthLoading(false);
  setTimeout(() => $(tab === 'register' ? '#rUsername' : '#lUsername').focus(), 50);
}

function switchAuthTab(which) {
  const isLogin = which === 'login';
  $('#tabLogin').classList.toggle('is-active', isLogin);
  $('#tabRegister').classList.toggle('is-active', !isLogin);
  $('#loginForm').classList.toggle('is-hidden', !isLogin);
  $('#registerForm').classList.toggle('is-hidden', isLogin);
}

function setAuthLoading(on) {
  for (const [btn, label] of [
    ['#loginSubmit', '登 录'],
    ['#registerSubmit', '注册并登录'],
  ]) {
    const b = $(btn);
    b.disabled = on;
    b.querySelector('.btn-label').textContent = on ? '请稍候…' : label;
    b.querySelector('.spinner').classList.toggle('is-hidden', !on);
  }
}

async function submitAuth(kind) {
  const isLogin = kind === 'login';
  const errBox = $(isLogin ? '#loginError' : '#registerError');
  errBox.classList.add('is-hidden');

  const body = isLogin
    ? { username: $('#lUsername').value.trim(), password: $('#lPassword').value }
    : {
        username: $('#rUsername').value.trim(),
        password: $('#rPassword').value,
        displayName: $('#rDisplayName').value.trim(),
      };

  if (!body.username || !body.password) {
    errBox.textContent = '请填写用户名和密码';
    errBox.classList.remove('is-hidden');
    return;
  }
  if (!isLogin && body.password !== $('#rPassword2').value) {
    errBox.textContent = '两次输入的密码不一致';
    errBox.classList.remove('is-hidden');
    return;
  }

  setAuthLoading(true);
  try {
    state.user = await api.post('/api/auth/' + kind, body);
    $('#auth').classList.add('is-hidden');
    toast((isLogin ? '欢迎回来，' : '注册成功，') + state.user.displayName, 'success');
    await init();
  } catch (e) {
    errBox.textContent = e.message;
    errBox.classList.remove('is-hidden');
  } finally {
    setAuthLoading(false);
  }
}

async function logout() {
  document.querySelectorAll('.modal-overlay').forEach((el) => el.classList.add('is-hidden'));
  if (typeof closePopover === 'function') closePopover();
  disconnectWebEvents();
  try { await api.post('/api/auth/logout'); } catch (_) { /* 忽略 */ }
  location.reload();
}

function showWelcome() {
  resetAddForm();
  // 已有账号时（从设置点“+添加邮箱”进入）显示返回按钮；
  // 新账号初始化、名下尚无邮箱时不显示。
  $('#welcomeBack').classList.toggle('is-hidden', !(state.accounts && state.accounts.length));
  $('#app').classList.add('is-hidden');
  $('#welcome').classList.remove('is-hidden');
  setTimeout(() => $('#fEmail').focus(), 50);
}

// 添加邮箱页返回主界面：主界面数据仍在内存，直接切回即可
function backFromWelcome() {
  if (!state.accounts || !state.accounts.length) return;
  $('#welcome').classList.add('is-hidden');
  $('#app').classList.remove('is-hidden');
}

async function enterApp(accountID, restoreView, opts) {
  // 支持来自桌面通知的直达参数：?open_acc=...&open_mb=...&open_uid=...
  let deepAcc = 0, deepMb = '', deepUid = 0;
  try {
    const sp = new URLSearchParams(window.location.search);
    deepAcc = parseInt(sp.get('open_acc') || '0', 10) || 0;
    deepMb = sp.get('open_mb') || '';
    deepUid = parseInt(sp.get('open_uid') || '0', 10) || 0;
    if (deepAcc || deepMb || deepUid) {
      window.history.replaceState({}, '', '/');
    }
  } catch (_) {}

  const targetAccID = (deepAcc && state.accounts.some((a) => a.id === deepAcc)) ? deepAcc : accountID;
  const acc = state.accounts.find((a) => a.id === targetAccID);
  if (!acc) return;
  state.current = acc;
  connectWebEvents();
  $('#welcome').classList.add('is-hidden');
  $('#app').classList.remove('is-hidden');
  await loadAllFolders();
  // 尝试恢复上次查看的文件夹（或直达通知指定文件夹），验证文件夹是否存在
  let view = restoreView;
  if (deepAcc) {
    view = { type: 'folder', mailbox: deepMb || 'INBOX' };
  }
  if (!view || view.type !== 'folder' ||
      (view.mailbox !== 'INBOX' && !state.folders.some(f => f.name === view.mailbox))) {
    view = { type: 'folder', mailbox: 'INBOX' };
  }
  // switchView 会清空 varmail_last_open，先读取再恢复
  const savedOpen = loadLastOpen();
  await switchView(view);
  if (deepAcc) {
    if (deepUid > 0) {
      await openMessage(view.mailbox, deepUid, acc.id);
    }
    return;
  }
  // 恢复上次打开的邮件（仅当账号与文件夹均匹配时）
  if (savedOpen && (!savedOpen.accountId || savedOpen.accountId === acc.id) &&
      view.type === 'folder' && savedOpen.mailbox === view.mailbox) {
    await openMessage(savedOpen.mailbox, savedOpen.uid, acc.id);
  }
  document.body.classList.remove('reading-active');
  // 联动当前账号的首次/历史同步进度，邮件陆续入库时自动刷新列表
  watchCurrentSync(acc.id, opts);
}

/* ---------------- Web SSE 实时推送 + 主界面同步进度联动 ---------------- */

function disconnectWebEvents() {
  if (state.sseRefreshTimer) {
    clearTimeout(state.sseRefreshTimer);
    state.sseRefreshTimer = null;
  }
  if (state.eventSource) {
    try { state.eventSource.close(); } catch (_) {}
    state.eventSource = null;
  }
}

function connectWebEvents() {
  if (typeof EventSource === 'undefined') return;
  if (state.eventSource && state.eventSource.readyState !== EventSource.CLOSED) return;

  const pendingFolders = new Set();
  const pendingMessages = new Set();
  const flushUpdates = async () => {
    state.sseRefreshTimer = null;
    const fIds = [...pendingFolders];
    const mIds = [...pendingMessages];
    pendingFolders.clear();
    pendingMessages.clear();
    if (!state.current) return;
    const curId = state.current.id;
    try {
      if (fIds.some((id) => id !== curId)) {
        await loadAllFolders();
      } else if (fIds.includes(curId)) {
        await loadFolders();
      }
      if (state.mode !== 'contacts' && (
        (mIds.includes(curId) && state.view.type === 'folder') ||
        (mIds.length > 0 && state.view.type === 'unified')
      )) {
        await loadView(true);
      }
    } catch (_) {}
  };
  const scheduleFlush = () => {
    if (state.sseRefreshTimer) return;
    state.sseRefreshTimer = setTimeout(flushUpdates, 250);
  };

  const es = new EventSource('/api/events');
  state.eventSource = es;
  es.addEventListener('sync', (ev) => {
    let data;
    try { data = JSON.parse(ev.data); } catch (_) { return; }
    if (!data || !data.accountId) return;
    if (!state.accounts.some((a) => a.id === data.accountId)) return;

    const isCurrent = state.current && state.current.id === data.accountId;
    const tok = state.listSyncToken && state.listSyncToken.accId === data.accountId
      ? state.listSyncToken : null;

    if (data.kind === 'folders') {
      pendingFolders.add(data.accountId);
      scheduleFlush();
    } else if (data.kind === 'messages') {
      pendingFolders.add(data.accountId);
      pendingMessages.add(data.accountId);
      scheduleFlush();
      if (data.fetched > 0 && (!data.progress || !data.progress.running)) {
        notifyNewMailWeb(data.accountId, data.fetched);
      }
    }

    if (isCurrent && data.progress) {
      const p = data.progress;
      renderSyncBanner(p);
      if (p.running) {
        state.listSyncing = true;
        if (tok) {
          tok.wasRunning = true;
          tok.lastDone = p.done;
          tok.lastFoldersDone = p.foldersDone;
          tok.lastFoldersTotal = p.foldersTotal;
        }
      }
    }

    if (data.kind === 'done') {
      pendingFolders.add(data.accountId);
      pendingMessages.add(data.accountId);
      scheduleFlush();
      if (isCurrent) {
        state.listSyncing = false;
        if (state.listSyncTimer) {
          clearInterval(state.listSyncTimer);
          state.listSyncTimer = null;
        }
        if (data.progress) renderSyncBanner(data.progress);
        if (!tok || !tok.finishedNotified) {
          if (tok) tok.finishedNotified = true;
          if (data.progress && data.progress.error) {
            toast('同步异常：' + data.progress.error, 'error', 6000);
          } else {
            toast('邮件同步完成', 'success');
          }
        }
      }
    }
  });
}

function renderSyncBanner(p) {
  const bar = $('#listSyncBanner');
  if (!bar) return;
  if (p && p.running) {
    const pct = Math.max(0, Math.min(100, p.percent || 0));
    let label = '正在同步邮件…';
    if (p.total > 0) {
      label = `正在同步邮件… 已收取 ${p.done || 0} / ${p.total} 封`;
    } else if (p.foldersTotal > 0) {
      label = `正在扫描文件夹（${p.foldersDone || 0} / ${p.foldersTotal}）…`;
    }
    bar.classList.remove('is-hidden', 'is-error');
    bar.innerHTML =
      `<div class="lsb-head">` +
        `<span class="lsb-text">${esc(label)}</span>` +
        `<span class="lsb-pct">${pct}%</span>` +
      `</div>` +
      `<div class="lsb-track"><div class="lsb-fill" style="width:${pct}%"></div></div>`;
    return;
  }
  if (p && p.error) {
    bar.classList.remove('is-hidden');
    bar.classList.add('is-error');
    bar.innerHTML =
      `<div class="lsb-head"><span class="lsb-text">同步异常：${esc(p.error)}</span></div>` +
      `<div class="lsb-actions">` +
        `<button type="button" class="lsb-btn" data-lsb="retry">重试同步</button>` +
        `<button type="button" class="lsb-btn lsb-btn-muted" data-lsb="dismiss">关闭</button>` +
      `</div>`;
    bar.querySelector('[data-lsb="retry"]')?.addEventListener('click', () => {
      bar.classList.add('is-hidden');
      manualSync();
    });
    bar.querySelector('[data-lsb="dismiss"]')?.addEventListener('click', () => {
      bar.classList.add('is-hidden');
    });
    return;
  }
  bar.classList.add('is-hidden');
  bar.classList.remove('is-error');
  bar.innerHTML = '';
}

function stopListSyncWatch() {
  state.listSyncToken = null;
  state.listSyncing = false;
  if (state.listSyncTimer) {
    clearInterval(state.listSyncTimer);
    state.listSyncTimer = null;
  }
  const bar = $('#listSyncBanner');
  if (bar) {
    bar.classList.add('is-hidden');
    bar.classList.remove('is-error');
    bar.innerHTML = '';
  }
}

function watchCurrentSync(accId, opts) {
  stopListSyncWatch();
  if (!accId) return;
  const newlyAdded = !!(opts && opts.newlyAdded);
  const token = {
    accId,
    wasRunning: false,
    newlyAdded,
    graceUntil: newlyAdded ? Date.now() + 15000 : 0,
    refreshedOnce: false,
    finishedNotified: false,
    lastDone: -1,
    lastFoldersDone: -1,
    lastFoldersTotal: -1,
  };
  state.listSyncToken = token;

  const tick = async () => {
    if (state.listSyncToken !== token || !state.current || state.current.id !== accId) {
      stopListSyncWatch();
      return;
    }
    let p;
    try {
      p = await api.get('/api/accounts/' + accId + '/sync-progress');
    } catch (_) { return; }
    if (state.listSyncToken !== token || !state.current || state.current.id !== accId) return;

    const prevSyncing = !!state.listSyncing;
    if (p && p.running) {
      token.wasRunning = true;
      state.listSyncing = true;
      renderSyncBanner(p);
      const progressed = (p.done !== token.lastDone) ||
        (p.foldersDone !== token.lastFoldersDone) ||
        (p.foldersTotal !== token.lastFoldersTotal);
      token.lastDone = p.done;
      token.lastFoldersDone = p.foldersDone;
      token.lastFoldersTotal = p.foldersTotal;
      if (progressed) {
        try {
          await loadFolders();
          if (state.mode !== 'contacts' && state.view.type === 'folder') {
            await loadView(true);
          }
        } catch (_) {}
      } else if (!prevSyncing && !state.messages.length) {
        renderList();
      }
      return;
    }

    // 刚添加的邮箱若首轮查询时后台同步已极快完成（或尚在冷启动），
    // 先主动刷新一次文件夹与列表；若文件夹仍为空，在宽限期内继续轮询等待。
    if (token.newlyAdded && !token.refreshedOnce) {
      token.refreshedOnce = true;
      try {
        await loadFolders();
        if (state.mode !== 'contacts' && state.view.type === 'folder') {
          await loadView(true);
        }
      } catch (_) {}
    }
    if (token.newlyAdded && !token.wasRunning && !(p && p.error) &&
        state.folders.length === 0 && Date.now() < token.graceUntil) {
      return;
    }

    state.listSyncing = false;
    if (state.listSyncTimer) {
      clearInterval(state.listSyncTimer);
      state.listSyncTimer = null;
    }
    renderSyncBanner(p);
    if (token.wasRunning) {
      try {
        await loadFolders();
        if (state.mode !== 'contacts' && state.view.type === 'folder') {
          await loadView(true);
        }
      } catch (_) {}
      if (!token.finishedNotified) {
        token.finishedNotified = true;
        if (p && p.error) {
          toast('同步异常：' + p.error, 'error', 6000);
        } else {
          toast('邮件同步完成', 'success');
        }
      }
    } else if (prevSyncing && !state.messages.length) {
      renderList();
    }
  };

  tick();
  state.listSyncTimer = setInterval(tick, 2000);
}

/* =====================================================================
   添加账号表单
   ===================================================================== */

function resetAddForm() {
  $('#addForm').reset();
  $('#presetHint').classList.add('is-hidden');
  $('#advancedBox').classList.add('is-hidden');
  $('#addError').classList.add('is-hidden');
  advancedFilledDomain = null;
  state.newAccColor = -1;
  $('#fColorPick').innerHTML = colorPickerHTML(-1, null, '邮');
  setAddLoading(false);
}

function setAddLoading(on) {
  const btn = $('#addSubmit');
  btn.disabled = on;
  btn.querySelector('.btn-label').textContent = on ? '正在验证并连接（最多 30 秒）…' : '登录并同步邮件';
  btn.querySelector('.spinner').classList.toggle('is-hidden', !on);
  // Outlook 授权按钮同样显示加载态
  const oaBtn = $('#outlookOAuthBtn');
  if (oaBtn) {
    oaBtn.disabled = on;
    oaBtn.querySelector('.btn-label').textContent = on ? '正在发起授权…' : '使用 Microsoft 账户授权登录（Outlook）';
    oaBtn.querySelector('.spinner').classList.toggle('is-hidden', !on);
  }
}

function findPreset(emailAddr) {
  const at = emailAddr.lastIndexOf('@');
  if (at < 0) return null;
  const domain = emailAddr.slice(at + 1).toLowerCase();
  if (!domain) return null;
  return (window.__presets || []).find((x) => x.domains.some((d) => d === domain)) || null;
}

function detectHint(emailAddr) {
  const at = emailAddr.lastIndexOf('@');
  if (at < 0) return null;
  const domain = emailAddr.slice(at + 1).toLowerCase();
  const p = findPreset(emailAddr);
  if (!p) {
    return {
      name: '自定义邮箱',
      text: '未识别该服务商，将默认使用 imap.' + esc(domain) + ' / smtp.' + esc(domain) + '，如连接失败可手动设置参数。',
    };
  }
  const domestic = ['163.com', '163.net', '126.com', 'yeah.net', 'qq.com', 'foxmail.com',
    'sina.com', 'sina.cn', 'sohu.com', '139.com', 'aliyun.com', '21cn.com', 'tom.com'];
  let extra = '';
  if (domestic.includes(domain)) {
    extra = '<br><b>请使用「客户端授权码」而非常用登录密码</b>：先在邮箱网页设置中开启 IMAP/SMTP 服务，生成授权码后填到上方密码框。';
  } else if (domain === 'gmail.com') {
    extra = '<br>Gmail 需开启两步验证并使用「应用专用密码」。';
  } else if (domain === 'outlook.com' || domain === 'hotmail.com' || domain === 'live.com' || domain === 'msn.com') {
    extra = '<br><b>Outlook 已禁用密码登录</b>，请使用下方「Microsoft 账户授权登录」按钮。';
  }
  return { name: p.name, text: '已识别为：<b>' + esc(p.name) + '</b>，服务器参数将自动填写。' + extra };
}

// 上次按邮箱域名自动填充手动设置时的域名。域名不变时不重复覆盖，
// 避免用户调整邮箱名前缀或手动改过参数后被再次冲掉。
let advancedFilledDomain = null;

function fillAdvancedFromEmail(emailAddr) {
  const at = emailAddr.lastIndexOf('@');
  const domain = at >= 0 ? emailAddr.slice(at + 1).toLowerCase() : '';
  if (domain === advancedFilledDomain) return;
  advancedFilledDomain = domain;
  const p = findPreset(emailAddr);
  // 识别到服务商则按预设填好全部参数；未识别则全部留空，由后端按域名通用默认值处理。
  $('#fImapHost').value = p ? p.imapHost : '';
  $('#fImapPort').value = p && p.imapPort ? p.imapPort : '';
  $('#fImapSec').value = p && p.imapSecurity ? p.imapSecurity : '';
  $('#fSmtpHost').value = p ? p.smtpHost : '';
  $('#fSmtpPort').value = p && p.smtpPort ? p.smtpPort : '';
  $('#fSmtpSec').value = p && p.smtpSecurity ? p.smtpSecurity : '';
}

/* Outlook OAuth2 授权登录（Device Code Flow） */
async function startOutlookOAuth() {
  const email = $('#fEmail').value.trim();
  if (!email.includes('@')) {
    const errBox = $('#addError');
    errBox.textContent = '请先填写有效的 Outlook 邮箱地址';
    errBox.classList.remove('is-hidden');
    return;
  }
  const displayName = $('#fName').value.trim() || email.split('@')[0];

  setAddLoading(true);
  try {
    const { sessionId, userCode, verifyUrl, qrCode } = await api.get('/api/oauth/start');

	    // 显示设备码和二维码，提示用户用手机扫码完成授权
	    const errBox = $('#addError');
	    errBox.innerHTML = `
	      <div class="oauth-box">
	        <div class="oauth-text">
	          <b class="oauth-title">请用手机完成授权：</b>
	          <ol class="oauth-steps">
	            <li><b>手机扫码</b>右侧二维码，或访问 <a href="${verifyUrl}" target="_blank">${verifyUrl}</a></li>
	            <li>输入设备码：<b class="oauth-code">${userCode}</b></li>
	            <li>登录您的 Microsoft 账号并同意授权</li>
	          </ol>
	          <span class="oauth-wait">授权完成后此页面将自动继续…</span>
	        </div>
	        ${qrCode ? `<div class="oauth-qr"><img src="${qrCode}" alt="授权二维码"></div>` : ''}
	      </div>`;
	    errBox.classList.remove('is-hidden');

    // 轮询授权结果
    const timer = setInterval(async () => {
      try {
        const q = new URLSearchParams({
          sessionId, email, displayName,
          remark: $('#fRemark').value.trim(),
          range: $('#fRange').value,
          color: String(state.newAccColor ?? -1),
        });
        const acc = await api.get('/api/oauth/status?' + q);
        if (acc && acc.id) {
          clearInterval(timer);
          state.accounts.push(acc);
          await enterApp(acc.id, null, { newlyAdded: true });
          toast('Outlook 账号添加成功，正在后台同步邮件', 'success');
          setAddLoading(false);
        }
      } catch (e) {
        if (e.status !== 200) {
          clearInterval(timer);
          setAddLoading(false);
          errBox.textContent = e.message;
          errBox.classList.remove('is-hidden');
        }
      }
    }, 3000);

    // 15 分钟超时
    setTimeout(() => {
      clearInterval(timer);
      setAddLoading(false);
    }, 15 * 60 * 1000);
  } catch (e) {
    const errBox = $('#addError');
    errBox.textContent = e.message;
    errBox.classList.remove('is-hidden');
    setAddLoading(false);
  }
}

async function submitAddAccount(ev) {
  ev.preventDefault();
  const errBox = $('#addError');
  errBox.classList.add('is-hidden');

  const email = $('#fEmail').value.trim();
  const password = $('#fPassword').value;
  if (!email.includes('@') || !password) {
    errBox.textContent = '请填写有效的邮箱地址与密码/授权码';
    errBox.classList.remove('is-hidden');
    return;
  }

  const body = {
    displayName: $('#fName').value.trim(),
    remark: $('#fRemark').value.trim(),
    syncRange: $('#fRange').value,
    email, password,
    username: $('#fUsername').value.trim(),
    imapHost: $('#fImapHost').value.trim(),
    imapPort: parseInt($('#fImapPort').value, 10) || 0,
    imapSecurity: $('#fImapSec').value,
    smtpHost: $('#fSmtpHost').value.trim(),
    smtpPort: parseInt($('#fSmtpPort').value, 10) || 0,
    smtpSecurity: $('#fSmtpSec').value,
    color: state.newAccColor ?? -1,
  };

  // Outlook 走 OAuth2，不走密码提交
  const domain = email.split('@')[1].toLowerCase();
  if (['outlook.com', 'hotmail.com', 'live.com', 'msn.com'].includes(domain)) {
    errBox.textContent = 'Outlook 已禁用密码登录，请使用下方「Microsoft 账户授权登录」按钮。';
    errBox.classList.remove('is-hidden');
    return;
  }

  setAddLoading(true);
  try {
    // 后端验证连接最长 30 秒；前端留 5 秒余量，服务端异常时也不会一直转圈。
    const acc = await api.post('/api/accounts', body, 35000);
    state.accounts.push(acc);
    await enterApp(acc.id, null, { newlyAdded: true });
    toast('账号添加成功，正在后台同步邮件', 'success');
  } catch (e) {
    errBox.textContent = e.message;
    errBox.classList.remove('is-hidden');
    setAddLoading(false);
  }
}

/* =====================================================================
   文件夹
   ===================================================================== */

// loadFolders 刷新当前账号文件夹（并保持 foldersMap 同步）
async function loadFolders() {
  if (!state.current) return;
  const list = await api.get('/api/accounts/' + state.current.id + '/folders');
  state.folders = list;
  state.foldersMap[state.current.id] = list;
  renderFolders();
}

// loadAllFolders 加载所有账号文件夹（侧栏并排显示用）
async function loadAllFolders() {
  const pairs = await Promise.all(state.accounts.map(async (a) => {
    try {
      const list = await api.get('/api/accounts/' + a.id + '/folders');
      return [a.id, list];
    } catch (_) {
      return [a.id, []];
    }
  }));
  state.foldersMap = {};
  for (const [id, list] of pairs) state.foldersMap[id] = list;
  if (state.current) state.folders = state.foldersMap[state.current.id] || [];
  renderFolders();
}

const ICON = {
  inbox: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5.5 5.5 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.5-6.5A2 2 0 0 0 16.8 4H7.2a2 2 0 0 0-1.7 1.5Z" fill="currentColor" fill-opacity=".18" stroke="none"/><path d="M22 12h-6l-2 3h-4l-2-3H2"/><path d="M5.5 5.5 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.5-6.5A2 2 0 0 0 16.8 4H7.2a2 2 0 0 0-1.7 1.5Z"/></svg>',
  star: '<svg viewBox="0 0 24 24" width="17" height="17" fill="currentColor"><path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5L12 17.3l-5.8 3.1 1.1-6.5L2.6 9.3l6.5-.9z"/><path d="M19.4 2.6l.55 1.45L21.4 4.6l-1.45.55-.55 1.45-.55-1.45L17.4 4.6l1.45-.55z" fill-opacity=".6"/></svg>',
  drafts: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" fill="currentColor" fill-opacity=".18" stroke="none"/><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6"/><path d="M8 13.5h8M8 17h5" stroke-width="1.5" opacity=".45"/></svg>',
  sent: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m22 2-7 20-4-9-9-4z" fill="currentColor" fill-opacity=".25" stroke="none"/><path d="m22 2-7 20-4-9-9-4z"/><path d="M22 2 11 13"/></svg>',
  junk: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" fill="currentColor" fill-opacity=".22" stroke="none"/><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/></svg>',
  trash: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6" fill="currentColor" fill-opacity=".2" stroke="none"/><path d="M3 6h18"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/><path d="M9.5 10v6M14.5 10v6" stroke-width="1.5" opacity=".4"/></svg>',
  folder: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.7-.9L9.6 4H4a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2Z" fill="currentColor" fill-opacity=".2" stroke="none"/><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.7-.9L9.6 4H4a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2Z"/></svg>',
  replyAll: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m5.5 7-4 4 4 4" opacity=".3"/><path d="m8 7-5 5 5 5"/><path d="m14 7-5 5 5 5"/><path d="M8 12h13"/></svg>',
  forward: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m18.5 7 4 4-4 4" opacity=".3"/><path d="M16 7l5 5-5 5"/><path d="M3 12h18"/></svg>',
  unread: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="4" width="20" height="16" rx="2" fill="currentColor" fill-opacity=".2" stroke="none"/><rect x="2" y="4" width="20" height="16" rx="2"/><path d="m22 7-10 5L2 7"/></svg>',
  read: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="5" width="16" height="14" rx="2" fill="currentColor" fill-opacity=".2" stroke="none"/><rect x="4" y="5" width="16" height="14" rx="2"/><path d="m9 12.5 2 2 4-4.5"/></svg>',
  move: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.7-.9L9.6 4H4a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2Z" fill="currentColor" fill-opacity=".2" stroke="none"/><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.7-.9L9.6 4H4a2 2 0 0 0-2 2v12c0 1.1.9 2 2 2Z"/><path d="M12 11v6"/><path d="m9 14 3 3 3-3"/></svg>',
  notJunk: '<svg viewBox="0 0 24 24" width="17" height="17" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" fill="currentColor" fill-opacity=".2" stroke="none"/><path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z"/><path d="m9 12 2 2 4-4"/></svg>',
  warn: '<svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z" fill="currentColor" fill-opacity=".18" stroke="none"/><path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/><path d="M12 9v4M12 17h.01"/></svg>',
};

function folderIcon(special) {
  return ICON[special] || ICON.folder;
}

function isActiveFolder(accId, name) {
  return state.view.type === 'folder' && state.view.mailbox === name &&
    state.current && state.current.id === accId;
}

function isActiveStarred(accId) {
  return state.view.type === 'starred' && state.current && state.current.id === accId;
}

function isJunkFolder(f) {
  if (!f) return false;
  if (f.special === 'junk') return true;
  const re = /^(junk|junk e-?mail|spam|bulk mail|垃圾邮件|垃圾信箱|垃圾箱)$/i;
  return re.test(String(f.displayName || '').trim()) || re.test(String(f.name || '').trim());
}

function isJunkMailbox(mailboxName, accId) {
  if (!mailboxName) return false;
  const folders = (accId && state.foldersMap[accId]) || state.folders || [];
  const f = folders.find((x) => x.name === mailboxName);
  if (f) return isJunkFolder(f);
  return /^(junk|junk e-?mail|spam|bulk mail|垃圾邮件|垃圾信箱|垃圾箱)$/i.test(String(mailboxName).trim());
}

function inboxFolderName(accId) {
  const folders = (accId && state.foldersMap[accId]) || state.folders || [];
  const inbox = folders.find((f) => f.special === 'inbox') ||
    folders.find((f) => f.name.toUpperCase() === 'INBOX');
  return inbox ? inbox.name : 'INBOX';
}

function folderItemHTML(accId, f) {
  // 垃圾邮件文件夹仍显示自身未读数（灰底弱化），但不计入账号未读总数。
  const badge = f.unread > 0
    ? `<span class="fi-badge${isJunkFolder(f) ? ' is-muted' : ''}">${f.unread > 999 ? '999+' : f.unread}</span>`
    : '';
  return `<button class="folder-item ${isActiveFolder(accId, f.name) ? 'is-active' : ''}" data-acc="${accId}" data-folder="${esc(f.name)}">
    ${folderIcon(f.special)}
    <span class="fi-name">${esc(f.displayName)}</span>
    ${badge}
  </button>`;
}

function renderFolders() {
  const nav = $('#folderNav');
  nav.innerHTML = '';

  // 计算跨账号总未读数（排除垃圾邮件夹），同步浏览器标签页标题
  let allInboxUnread = 0;
  let allNonJunkUnread = 0;
  for (const a of state.accounts) {
    const fs = state.foldersMap[a.id] || [];
    for (const f of fs) {
      if (isJunkFolder(f)) continue;
      const u = f.unread || 0;
      allNonJunkUnread += u;
      if (f.special === 'inbox' || String(f.name || '').toUpperCase() === 'INBOX') {
        allInboxUnread += u;
      }
    }
  }
  document.title = allNonJunkUnread > 0
    ? `(${allNonJunkUnread > 99 ? '99+' : allNonJunkUnread}) Varmail 万脉邮箱`
    : 'Varmail 万脉邮箱';

  // 聚合视图（多账号快捷入口）
  if (state.accounts.length > 0) {
    const uBlock = el('div', 'unified-block');
    const isU = (k) => state.view.type === 'unified' && state.view.kind === k;
    uBlock.innerHTML =
      `<div class="unified-label">全部邮箱</div>
       <button class="folder-item ${isU('inbox') ? 'is-active' : ''}" data-unified="inbox">
         ${ICON.inbox}<span class="fi-name">全部收件箱</span>
         ${allInboxUnread > 0 ? `<span class="fi-badge">${allInboxUnread > 999 ? '999+' : allInboxUnread}</span>` : ''}
       </button>
       <button class="folder-item ${isU('unread') ? 'is-active' : ''}" data-unified="unread">
         ${ICON.unread}<span class="fi-name">全部未读</span>
         ${allNonJunkUnread > 0 ? `<span class="fi-badge">${allNonJunkUnread > 999 ? '999+' : allNonJunkUnread}</span>` : ''}
       </button>
       <button class="folder-item ${isU('starred') ? 'is-active' : ''}" data-unified="starred">
         ${ICON.star}<span class="fi-name">全部星标</span>
       </button>`;
    nav.appendChild(uBlock);
  }

  for (const a of state.accounts) {
    const folders = state.foldersMap[a.id] || [];
    const collapsed = state.collapsedAccs.has(a.id);
    const isCurrent = state.current && state.current.id === a.id && state.view.type !== 'unified';
    const hasHealthError = a.health && a.health.status === 'error';

    const block = el('div', 'acc-block' + (isCurrent ? ' is-current' : '') +
      (hasHealthError ? ' has-health-error' : ''));

    // 账号头（点击折叠/展开）；未读总数默认排除垃圾邮件文件夹
    const totalUnread = folders.reduce((n, f) => n + (isJunkFolder(f) ? 0 : (f.unread || 0)), 0);
    block.innerHTML =
      `<button class="acc-head" data-acc-head="${a.id}" draggable="true" type="button">
        ${accAvatarHTML(a, 'av-sm')}
        <span class="acc-head-meta">
          <span class="acc-head-name">${esc(a.remark || a.email)}</span>
          ${a.remark ? `<span class="acc-head-mail">${esc(a.email)}</span>` : ''}
        </span>
        <span class="acc-add-folder" data-new-folder="${a.id}" title="新建文件夹" role="button" tabindex="0">＋</span>
        ${hasHealthError ? `<span class="acc-health-warn" data-health-acc="${a.id}" title="邮箱连接异常，点击查看原因" role="button" tabindex="0">${ICON.warn}</span>` : ''}
        ${totalUnread > 0 ? `<span class="fi-badge">${totalUnread > 999 ? '999+' : totalUnread}</span>` : ''}
        <svg class="acc-caret ${collapsed ? 'is-collapsed' : ''}" viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg>
      </button>`;

    if (!collapsed) {
      const list = el('div', 'acc-folders');
      const usable = folders.filter((f) => !/(^|\s)\\NoSelect(\s|$)/i.test(f.attrs));
      const inbox = usable.find((f) => f.special === 'inbox') ||
        usable.find((f) => f.name.toUpperCase() === 'INBOX');

      // 收件箱 + 星标
      list.insertAdjacentHTML('beforeend',
        `<button class="folder-item ${inbox && isActiveFolder(a.id, inbox.name) ? 'is-active' : ''}" data-acc="${a.id}" data-folder="${inbox ? esc(inbox.name) : 'INBOX'}">
          ${ICON.inbox}<span class="fi-name">收件箱</span>
          ${inbox && inbox.unread > 0 ? '<span class="fi-badge">' + (inbox.unread > 999 ? '999+' : inbox.unread) + '</span>' : ''}
        </button>`);
      list.insertAdjacentHTML('beforeend',
        `<button class="folder-item ${isActiveStarred(a.id) ? 'is-active' : ''}" data-acc="${a.id}" data-starred="1">
          ${ICON.star}<span class="fi-name">星标邮件</span>
        </button>`);

      // 其余文件夹
      const shown = new Set();
      if (inbox) shown.add(inbox.name);
      const order = { drafts: 0, sent: 1, junk: 2, trash: 3 };
      const rest = usable
        .filter((f) => !shown.has(f.name))
        .sort((x, y) => {
          const ox = order[x.special] ?? 9, oy = order[y.special] ?? 9;
          return ox !== oy ? ox - oy : String(x.displayName).localeCompare(String(y.displayName), 'zh-CN');
        });
      for (const f of rest) list.insertAdjacentHTML('beforeend', folderItemHTML(a.id, f));

      block.appendChild(list);
    }

    nav.appendChild(block);
  }
}

/* ---------------- 邮箱连接状态提示 ---------------- */

let healthAccId = null;
let healthPollTimer = null;

function openHealthDialog(id) {
  const a = state.accounts.find((x) => x.id === id);
  if (!a) return;
  healthAccId = id;
  $('#healthTitle').textContent = (a.remark || a.email) + ' · 连接状态';
  renderHealthDialog();
  $('#healthModal').classList.remove('is-hidden');
}

function closeHealthDialog() {
  $('#healthModal').classList.add('is-hidden');
}

function renderHealthDialog() {
  const a = state.accounts.find((x) => x.id === healthAccId);
  if (!a) return;
  const h = a.health || { status: 'unknown' };
  const statusHtml = h.status === 'ok'
    ? '<span class="health-state is-ok">● 连接正常</span>'
    : (h.status === 'error'
      ? '<span class="health-state is-error">● 连接异常</span>'
      : '<span class="health-state">● 尚未检测</span>');
  $('#healthBody').innerHTML = statusHtml +
    (h.reason ? `<div class="health-row"><div class="health-row-label">问题原因</div><div class="health-reason">${esc(h.reason)}</div></div>` : '') +
    (h.hint ? `<div class="health-row"><div class="health-row-label">建议处理方式</div><div class="health-hint">${esc(h.hint)}</div></div>` : '') +
    (h.checkedAt ? `<div class="health-row-label" style="margin-top:15px">最后检测：${esc(fmtFullTime(new Date(h.checkedAt)))}</div>` : '') +
    (h.detail ? `<details class="health-detail"><summary>查看原始错误信息</summary><pre>${esc(h.detail)}</pre></details>` : '');
}

async function recheckHealth() {
  if (!healthAccId) return;
  const btn = $('#healthRecheck');
  btn.disabled = true;
  btn.textContent = '检测中…';
  try {
    const h = await api.post('/api/accounts/' + healthAccId + '/health-check', {}, 25000);
    const acc = state.accounts.find((x) => x.id === healthAccId);
    if (acc) acc.health = h;
    renderFolders();
    renderHealthDialog();
    toast(h.status === 'error' ? '仍然无法连接：' + (h.reason || '未知原因')
      : '连接正常，可以正常收发邮件', h.status === 'error' ? 'error' : 'success');
  } catch (e) {
    toast('检测失败：' + e.message, 'error');
  } finally {
    btn.disabled = false;
    btn.textContent = '重新检测';
  }
}

// 每 30 秒拉取一次账号健康状态；只在状态变化时重绘侧栏，避免影响正常操作。
async function refreshHealth() {
  if (!state.user || !state.accounts.length || document.visibilityState !== 'visible') return;
  try {
    const list = await api.get('/api/accounts');
    let changed = false;
    for (const fresh of list) {
      const acc = state.accounts.find((x) => x.id === fresh.id);
      if (!acc) continue;
      const oldStatus = acc.health && acc.health.status;
      acc.health = fresh.health;
      if (oldStatus !== (fresh.health && fresh.health.status)) changed = true;
    }
    if (changed) renderFolders();
    if (!$('#healthModal').classList.contains('is-hidden')) renderHealthDialog();
  } catch (_) { /* 轮询失败不影响正常使用 */ }
}

function startHealthPolling() {
  if (healthPollTimer) return;
  healthPollTimer = setInterval(refreshHealth, 30000);
}

function specialOfFolderName(name, accId) {
  const folders = (accId && state.foldersMap[accId]) || state.folders || [];
  const f = folders.find((x) => x.name === name);
  return f ? f.special : '';
}

/* ---------------- 侧边栏邮箱拖拽排序 ---------------- */

// reorderAccounts 把 dragId 的账号移动到 targetId 账号之前，重渲染并持久化。
function reorderAccounts(dragId, targetId) {
  const list = state.accounts.slice();
  const from = list.findIndex((a) => a.id === dragId);
  const to = list.findIndex((a) => a.id === targetId);
  if (from < 0 || to < 0 || from === to) return;
  const [moved] = list.splice(from, 1);
  list.splice(to, 0, moved);
  state.accounts = list;
  renderFolders();
  api.put('/api/accounts/order', { ids: list.map((a) => a.id) })
    .catch((e) => toast('排序保存失败：' + e.message, 'error'));
}

// bindAccDrag 给侧边栏挂载邮箱拖拽排序的事件委托（HTML5 原生拖拽，仅桌面端）。
function bindAccDrag() {
  const nav = $('#folderNav');
  if (!nav) return;
  let dragAccId = null;

  nav.addEventListener('dragstart', (e) => {
    const head = e.target.closest && e.target.closest('.acc-head');
    if (!head) return;
    dragAccId = Number(head.dataset.accHead);
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', String(dragAccId));
    head.classList.add('is-dragging');
  });
  nav.addEventListener('dragend', () => {
    dragAccId = null;
    nav.querySelectorAll('.is-dragging').forEach((h) => h.classList.remove('is-dragging'));
    nav.querySelectorAll('.drag-before').forEach((b) => b.classList.remove('drag-before'));
  });
  nav.addEventListener('dragover', (e) => {
    if (dragAccId == null) return;
    const block = e.target.closest('.acc-block');
    if (!block) return;
    const head = block.querySelector('.acc-head');
    e.preventDefault();
    e.dataTransfer.dropEffect = 'move';
    nav.querySelectorAll('.drag-before').forEach((b) => b.classList.remove('drag-before'));
    if (Number(head && head.dataset.accHead) !== dragAccId) block.classList.add('drag-before');
  });
  nav.addEventListener('drop', (e) => {
    if (dragAccId == null) return;
    const block = e.target.closest('.acc-block');
    if (!block) return;
    e.preventDefault();
    const head = block.querySelector('.acc-head');
    const targetId = Number(head && head.dataset.accHead);
    if (targetId && targetId !== dragAccId) reorderAccounts(dragAccId, targetId);
  });
}

/* =====================================================================
   邮件列表
   ===================================================================== */

async function switchView(v) {
  exitContacts();
  exitSelectMode();
  state.view = v;
  state.selected.clear();
  state.openKey = null;
  clearLastOpen();
  saveLastView(state.current.id, v);
  renderFolders();
  updateListHeading();
  renderReadingEmpty();
  await loadView(true);
}

function updateListHeading() {
  const v = state.view;
  const acc = $('#listAcc');
  if (v.type === 'unified') {
    acc.textContent = '全';
    acc.title = '全部邮箱';
    acc.hidden = false;
    acc.style.background = 'var(--brand-tint)';
    acc.style.color = 'var(--brand-active)';
    const titles = { inbox: '全部收件箱', unread: '全部未读', starred: '全部星标' };
    $('#listTitle').textContent = titles[v.kind] || '全部收件箱';
  } else {
    const accName = state.current ? ((state.current.remark || '').trim() || state.current.email) : '';
    const ch = accName ? accName.charAt(0).toUpperCase() : '';
    acc.textContent = ch;
    acc.title = accName;
    acc.hidden = !ch;
    if (state.current) {
      const c = accColor(state.current);
      acc.style.background = c.bg;
      acc.style.color = c.fg;
    }
    if (v.type === 'starred') {
      $('#listTitle').textContent = '星标邮件';
    } else if (v.type === 'search') {
      const scopeTxt = state.searchScopes.length
        ? '（' + state.searchScopes.map(scopeLabel).join('/') + '）'
        : '';
      $('#listTitle').textContent = '搜索：' + v.q + scopeTxt;
    } else {
      $('#listTitle').textContent = mailboxShortName(v.mailbox);
    }
  }
  const ra = $('#readAllBtn');
  if (ra) ra.style.display = (state.mode !== 'contacts' && (v.type === 'folder' || v.type === 'unified')) ? '' : 'none';

  // 垃圾箱 / 回收站显示「清空」按钮
  const eb = $('#emptyFolderBtn');
  if (eb) {
    const sp = v.type === 'folder' ? specialOfFolderName(v.mailbox) : '';
    const canEmpty = v.type === 'folder' && (sp === 'trash' || sp === 'junk' || isJunkMailbox(v.mailbox));
    eb.classList.toggle('is-hidden', !canEmpty);
    eb.textContent = sp === 'trash' ? '清空回收站' : '清空垃圾箱';
  }
  // 筛选栏在通讯录视图隐藏
  const fb = $('#listFilterBar');
  if (fb) fb.classList.toggle('is-hidden', state.mode === 'contacts' || v.type === 'search');
}

function viewURL(reset) {
  const v = state.view;
  const fParam = state.listFilter ? '&filter=' + encodeURIComponent(state.listFilter) : '';
  const tParam = state.threadMode ? '&thread=1' : '';
  if (v.type === 'unified') {
    if (reset) state.offset = 0;
    return '/api/unified/' + encodeURIComponent(v.kind || 'inbox') +
      '?limit=' + (state.pageSize + 1) + '&offset=' + state.offset + fParam + tParam;
  }
  const base = '/api/accounts/' + state.current.id;
  if (v.type === 'starred') return base + '/starred' + (state.threadMode ? '?thread=1' : '');
  if (v.type === 'search') {
    let u = '/api/search?q=' + encodeURIComponent(v.q);
    for (const sc of state.searchScopes) u += '&scope=' + encodeURIComponent(sc);
    return u;
  }
  if (reset) state.offset = 0;
  return base + '/messages?mailbox=' + encodeURIComponent(v.mailbox) +
    '&limit=' + (state.pageSize + 1) + '&offset=' + state.offset + fParam + tParam;
}

async function loadView(reset) {
  if (reset) {
    state.messages = [];
    state.offset = 0;
    state.noMoreTipShown = false;
  }
  const url = viewURL(reset);
  let msgs = await api.get(url);

  if (state.view.type === 'folder' || state.view.type === 'unified') {
    state.hasMore = msgs.length > state.pageSize;
    if (state.hasMore) msgs = msgs.slice(0, state.pageSize);
    state.offset += msgs.length;
  } else {
    state.hasMore = false;
  }

  if (reset) state.messages = msgs;
  else state.messages = state.messages.concat(msgs);
  renderList();
}

const ATT_ICON = '<svg class="mi-attach-ic" viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m21.4 8.6-9.2 9.2a5.5 5.5 0 0 1-7.8-7.8l9.2-9.2a3.7 3.7 0 0 1 5.2 5.2l-9.2 9.2a1.8 1.8 0 0 1-2.6-2.6l8.5-8.5"/><path d="m18.6 11.4-6.8 6.8a3.8 3.8 0 0 1-5.4-5.4l7.5-7.5a2.5 2.5 0 0 1 3.6 3.6l-7.5 7.5a1.2 1.2 0 0 1-1.8-1.8l6.8-6.8" stroke-width="1.4" opacity=".4"/></svg>';

// 搜索范围显示名
const SCOPE_LABELS = { subject: '主题', from: '发件人', to: '收件人', body: '正文', attachment: '附件名' };
function scopeLabel(sc) { return SCOPE_LABELS[sc] || sc; }

// 搜索结果命中范围标签
function hitsHTML(m) {
  if (state.view.type !== 'search' || !m.hits || !m.hits.length) return '';
  return '<span class="mi-hits">' + m.hits.map((h) =>
    '<span class="mi-hit">' + esc(scopeLabel(h)) + '</span>').join('') + '</span>';
}

function listSender(m) {
  if (state.view.type === 'folder' && specialOfFolderName(state.view.mailbox) === 'sent') {
    if (m.toList && m.toList.length) {
      return '发给：' + (m.toList[0].name || m.toList[0].addr);
    }
    return '发给：(无收件人)';
  }
  return addrName(m);
}

function normalizeThreadSubject(subj) {
  return String(subj || '').replace(/^(\s*(re|fwd?|回复|转发|答复)\s*[:：]\s*)+/i, '').trim().toLowerCase();
}

function mailItemHTML(m, threadCount, hasUnread, isOpen) {
  const key = msgKey(m.mailbox, m.uid, m.accountId);
  const checked = state.selected.has(key);
  const unread = (typeof hasUnread === 'boolean') ? hasUnread : !m.seen;
  const open = (typeof isOpen === 'boolean') ? isOpen : (state.openKey === key);
  const box = (state.view.type !== 'folder')
    ? '<span class="mi-box">' + esc(mailboxShortName(m.mailbox)) + '</span>' : '';
  const own = state.accounts.find((a) => a.id === m.accountId) || state.current;
  const ac = own ? accColor(own) : null;
  const acc = (state.view.type === 'search' || state.view.type === 'unified') && own
    ? `<span class="mi-acc" style="background:${ac.bg};color:${ac.fg}">${esc(own.remark || own.email)}</span>` : '';
  const tBadge = threadCount > 1 ? `<span class="mi-thread-badge" title="该会话共 ${threadCount} 封往来邮件">${threadCount}</span>` : '';
  return `<div class="mail-item ${unread ? 'is-unread' : ''} ${open ? 'is-open' : ''}"
      data-mb="${esc(m.mailbox)}" data-uid="${m.uid}" data-acc="${m.accountId || ''}">
    <span class="mi-check"><input type="checkbox" class="item-check" ${checked ? 'checked' : ''}/></span>
    <div class="mi-body">
      <div class="mi-top">
        <span class="mi-sender">${esc(listSender(m))}${tBadge}</span>
        <span class="mi-time">${fmtListTime(new Date(m.date))}</span>
      </div>
      <div class="mi-subject">${esc(m.subject || '(无主题)')}</div>
      <div class="mi-bottom">
        <span class="mi-preview">${esc(m.preview || '')}</span>
        ${hitsHTML(m)}
        ${acc}
        ${box}
        ${m.hasAttach ? ATT_ICON : ''}
      </div>
    </div>
    <button class="mi-star ${m.flagged ? 'is-on' : ''}" data-star="${esc(m.mailbox)}" title="星标">
      <svg viewBox="0 0 24 24" width="15" height="15" fill="currentColor"><path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5L12 17.3l-5.8 3.1 1.1-6.5L2.6 9.3l6.5-.9z"/><path d="M19.4 2.6l.55 1.45L21.4 4.6l-1.45.55-.55 1.45-.55-1.45L17.4 4.6l1.45-.55z" fill-opacity=".6"/></svg>
    </button>
  </div>`;
}

function mailboxShortName(name) {
  if (name.toUpperCase() === 'INBOX') return '收件箱';
  const f = state.folders.find((x) => x.name === name);
  return f ? f.displayName : name;
}

const EMPTY_SVG = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="4" width="20" height="16" rx="3"/><path d="m3 7 9 7 9-7"/></svg>';

function renderList() {
  const box = $('#listScroll');
  box.innerHTML = '';

  $('#listCount').textContent = state.messages.length ? state.messages.length + ' 封' : '';

  if (!state.messages.length) {
    const empty = el('div', 'list-empty');
    let title = '这里空空如也';
    let sub = '该文件夹中暂时没有邮件';
    let tipHTML = '';
    if (state.view.type === 'search') {
      title = '没有找到相关邮件'; sub = '换个关键词试试';
    } else if (state.view.type === 'starred') {
      title = '还没有星标邮件'; sub = '点击邮件旁的星星即可收藏';
    } else if (state.listSyncing) {
      title = '正在同步邮件…'; sub = '首次同步正在后台进行，邮件会陆续显示，请稍候';
    } else if (state.view.type === 'folder' && state.current) {
      const email = (state.current.email || '').toLowerCase();
      const domain = email.includes('@') ? email.split('@')[1] : '';
      const isDomesticLimited = ['qq.com', 'foxmail.com', '163.com', '126.com', 'yeah.net'].includes(domain);
      if (isDomesticLimited) {
        tipHTML =
          '<div class="le-tip">提示：QQ / 网易邮箱网页端默认仅开放「最近 30 天」邮件给客户端收取。若近 30 天无邮件，请在网页端「设置 → 账户 → 收取选项」改为「全部」，再在 Varmail 设置中扩大收取范围。</div>' +
          '<button type="button" class="le-action" id="emptyOpenSettings">前往设置调整收取范围</button>';
      } else if (state.current.syncRange && state.current.syncRange !== 'all') {
        tipHTML =
          '<div class="le-tip">当前仅收取了「' + esc(rangeName(state.current.syncRange)) + '」内的邮件，如需查看更早的历史邮件可在设置中扩大收取范围。</div>' +
          '<button type="button" class="le-action" id="emptyOpenSettings">前往设置调整收取范围</button>';
      }
    }
    empty.innerHTML = EMPTY_SVG + '<div class="le-title">' + title + '</div><div class="le-sub">' + sub + '</div>' + tipHTML;
    const openBtn = empty.querySelector('#emptyOpenSettings');
    if (openBtn && state.current) {
      openBtn.addEventListener('click', () => {
        state.settingsSel = state.current.id;
        openSettings();
      });
    }
    box.appendChild(empty);
    updateSelectBar();
    return;
  }

  // 会话视图：按标准化主题 + 账号聚合，结合后端跨文件夹 threadCount 展示往来总条数与未读态
  let displayList = state.messages.map((m) => ({
    m,
    count: 1,
    hasUnread: !m.seen,
    isOpen: state.openKey === msgKey(m.mailbox, m.uid, m.accountId),
  }));
  if (state.threadMode && state.view.type !== 'search') {
    const groups = new Map();
    const collapsed = [];
    for (const m of state.messages) {
      const key = msgKey(m.mailbox, m.uid, m.accountId);
      const norm = normalizeThreadSubject(m.subject);
      const gk = norm ? ((m.accountId || 0) + '|' + norm) : key;
      const serverCount = m.threadCount || 1;
      const mUnread = !m.seen || !!m.threadUnread;
      const mOpen = state.openKey === key ||
        (Array.isArray(state.currentThread) && state.currentThread.some((tm) => msgKey(tm.mailbox, tm.uid, tm.accountId) === key));
      const existing = groups.get(gk);
      if (existing) {
        existing.localCount++;
        if (serverCount > existing.serverCount) existing.serverCount = serverCount;
        existing.count = Math.max(existing.localCount, existing.serverCount);
        if (mUnread) existing.hasUnread = true;
        if (mOpen) existing.isOpen = true;
      } else {
        const entry = {
          m,
          localCount: 1,
          serverCount,
          count: Math.max(1, serverCount),
          hasUnread: mUnread,
          isOpen: mOpen,
        };
        groups.set(gk, entry);
        collapsed.push(entry);
      }
    }
    displayList = collapsed;
  }

  let lastSep = '';
  for (const entry of displayList) {
    const m = entry.m;
    const sep = fmtSepLabel(new Date(m.date));
    if (sep !== lastSep) {
      box.appendChild(el('div', 'date-sep', sep));
      lastSep = sep;
    }
    const w = el('div');
    w.innerHTML = mailItemHTML(m, entry.count, entry.hasUnread, entry.isOpen);
    box.appendChild(w.firstChild);
  }

  if (state.hasMore) {
    const more = el('button', 'load-more', '加载更多邮件');
    more.addEventListener('click', () => loadView(false));
    box.appendChild(more);
  }

  updateSelectBar();
}

/* 滚动到底自动加载更多邮件（仅当前已收取的邮件，不触发服务器拉取）；
   本地已无更多时提示去设置里收取更多历史邮件。 */
$('#listScroll').addEventListener('scroll', () => {
  if (state.mode === 'contacts' || (state.view.type !== 'folder' && state.view.type !== 'unified')) return;
  const box = $('#listScroll');
  if (box.scrollTop + box.clientHeight < box.scrollHeight - 60) return;
  if (state.loadingMore) return;
  if (state.hasMore) {
    state.loadingMore = true;
    loadView(false).catch(() => {}).finally(() => { state.loadingMore = false; });
  } else if (state.messages.length && !state.noMoreTipShown) {
    state.noMoreTipShown = true;
    toast('没有更多邮件了，可在设置中收取更多历史邮件');
  }
});

/* ---------------- 多选 / 批量 ---------------- */

function enterSelectMode() {
  if (state.selectMode) return;
  state.selectMode = true;
  document.body.classList.add('select-mode');
  renderList();
}

function exitSelectMode() {
  if (!state.selectMode) return;
  state.selectMode = false;
  document.body.classList.remove('select-mode');
  state.selected.clear();
  renderList();
}

function updateSelectBar() {
  const bar = $('#selectBar');
  const n = state.selected.size;
  if (!state.selectMode && n === 0) {
    bar.classList.add('is-hidden');
  } else {
    bar.classList.remove('is-hidden');
  }
  $('#selectCount').textContent = n ? '已选 ' + n + ' 封' : '';

  // 同步全选框状态
  const all = $('#checkAll');
  const total = state.messages.length;
  all.checked = total > 0 && n === total;
  all.indeterminate = n > 0 && n < total;

  // “全部已读”在文件夹视图与聚合视图均可用
  const readAllBtn = bar.querySelector('[data-bulk="read-all"]');
  if (readAllBtn) readAllBtn.style.display =
    (state.view.type === 'folder' || state.view.type === 'unified') ? '' : 'none';
}

async function markAllReadFlow() {
  const v = state.view;
  if (v.type !== 'folder' && v.type !== 'unified') return;
  toast('正在标记全部已读，请稍候…', '', 0);
  try {
    let totalMarked = 0;
    if (v.type === 'folder') {
      const r = await api.post('/api/accounts/' + state.current.id + '/read-all',
        { mailbox: v.mailbox }, IMAP_OP_TIMEOUT);
      totalMarked = r.marked || 0;
    } else if (v.kind === 'inbox') {
      const tasks = [];
      for (const a of state.accounts) {
        const mb = inboxFolderName(a.id);
        const f = (state.foldersMap[a.id] || []).find((x) => x.name === mb);
        if (f && f.unread <= 0) continue;
        tasks.push(api.post('/api/accounts/' + a.id + '/read-all', { mailbox: mb }, IMAP_OP_TIMEOUT));
      }
      const res = await Promise.all(tasks);
      totalMarked = res.reduce((s, r) => s + (r.marked || 0), 0);
    } else if (v.kind === 'unread') {
      const tasks = [];
      for (const a of state.accounts) {
        for (const f of (state.foldersMap[a.id] || [])) {
          if (f.unread <= 0 || isJunkFolder(f) || f.special === 'trash') continue;
          tasks.push(api.post('/api/accounts/' + a.id + '/read-all', { mailbox: f.name }, IMAP_OP_TIMEOUT));
        }
      }
      const res = await Promise.all(tasks);
      totalMarked = res.reduce((s, r) => s + (r.marked || 0), 0);
    } else if (v.kind === 'starred') {
      const groups = new Map();
      for (const m of state.messages) {
        if (m.seen) continue;
        const acc = m.accountId || (state.current ? state.current.id : 0);
        const k = acc + '|' + m.mailbox;
        if (!groups.has(k)) groups.set(k, { acc, mailbox: m.mailbox, uids: [] });
        groups.get(k).uids.push(m.uid);
      }
      for (const g of groups.values()) {
        await api.post('/api/accounts/' + g.acc + '/flags',
          { mailbox: g.mailbox, uids: g.uids, op: 'read' }, IMAP_OP_TIMEOUT);
        totalMarked += g.uids.length;
      }
    }
    if (totalMarked > 0) toast('已将 ' + totalMarked + ' 封邮件全部标为已读', 'success');
    else toast('当前没有未读邮件');
    state.selected.clear();
    await Promise.all([loadAllFolders(), loadView(true)]);
  } catch (e) {
    toast('全部已读失败：' + e.message, 'error', 6000);
  }
}

async function bulkOp(kind) {
  if (kind === 'read-all') { markAllReadFlow(); return; }
  if (!state.selected.size) return;
  const items = Array.from(state.selected.values());

  if (kind === 'delete') {
    const inTrash = items.every((i) => specialOfFolderName(i.mailbox) === 'trash');
    if (inTrash && !window.confirm('选中邮件将被彻底删除，无法恢复。确定继续吗？')) return;
  }

  // 按账号 + 源文件夹分组（跨账号搜索结果可能选中不同账号的邮件）
  const groups = new Map();
  for (const i of items) {
    const acc = i.acc || (state.current ? state.current.id : 0);
    const k = acc + '|' + i.mailbox;
    if (!groups.has(k)) groups.set(k, { acc, mailbox: i.mailbox, uids: [] });
    groups.get(k).uids.push(i.uid);
  }

  // move 需要先弹文件夹选择框，等选好目的地再显示"处理中"
  if (kind !== 'move') {
    toast(kind === 'read' ? '正在标记已读，请稍候…' : '正在删除，请稍候…', '', 0);
  }
  try {
    if (kind === 'read') {
      for (const g of groups.values()) {
        await api.post('/api/accounts/' + g.acc + '/flags',
          { mailbox: g.mailbox, uids: g.uids, op: 'read' }, IMAP_OP_TIMEOUT);
      }
      toast('已标为已读', 'success');
    } else if (kind === 'delete') {
      for (const g of groups.values()) {
        await api.post('/api/accounts/' + g.acc + '/delete',
          { mailbox: g.mailbox, uids: g.uids }, IMAP_OP_TIMEOUT);
      }
      toast('已删除 ' + items.length + ' 封邮件', 'success');
    } else if (kind === 'move') {
      const dest = await pickFolder('移动到哪个文件夹？', null);
      if (!dest) return;
      toast('正在移动，请稍候…', '', 0);
      for (const g of groups.values()) {
        await api.post('/api/accounts/' + g.acc + '/move',
          { mailbox: g.mailbox, uids: g.uids, dest }, IMAP_OP_TIMEOUT);
      }
      toast('已移动到「' + mailboxShortName(dest) + '」', 'success');
    }
    state.selected.clear();
    await Promise.all([loadFolders(), loadView(true)]);
    renderReadingEmpty();
  } catch (e) {
    toast('操作失败：' + e.message, 'error', 6000);
  }
}

/* =====================================================================
   阅读邮件
   ===================================================================== */

// 打开邮件（若开启会话模式且该会话有多封往来邮件，则在右侧按时间线串联展示）。
// accId 用于跨账号搜索结果（该邮件可能不属于当前选中账号），不传时默认当前账号。
async function openMessage(mailboxName, uid, accId) {
  const acc = accId || (state.current ? state.current.id : 0);
  const key = msgKey(mailboxName, uid, acc);
  state.openKey = key;
  state.currentThread = null;
  state.threadExpanded = new Set();
  state.threadAllowExtImg = new Set();
  state.threadLoading = new Set();
  saveLastOpen(mailboxName, uid, acc);
  document.body.classList.add('reading-active');
  renderList(); // 更新高亮

  $('#reading').innerHTML =
    '<div class="reading-empty"><span class="spinner" style="border-color:#cfe0dc;border-top-color:var(--brand);width:26px;height:26px"></span></div>';

  if (state.threadMode) {
    let msgs = [];
    try {
      const q = '?mailbox=' + encodeURIComponent(mailboxName) + '&uid=' + uid;
      const res = await api.get('/api/accounts/' + acc + '/thread' + q);
      msgs = (res && Array.isArray(res.messages)) ? res.messages : [];
    } catch (e) {
      toast('打开会话失败：' + e.message, 'error');
      renderReadingEmpty();
      return;
    }
    if (!msgs.length) {
      renderReadingEmpty();
      return;
    }
    if (msgs.length === 1) {
      // 仅一封邮件时沿用单封阅读视图，界面更简洁
      const single = msgs[0];
      const skey = msgKey(single.mailbox, single.uid, single.accountId || acc);
      const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === skey);
      if (cached && !cached.seen) { cached.seen = true; cached.threadUnread = false; }
      renderList();
      renderReading(single);
      markMessageReadSilent(single, cached);
      return;
    }

    state.currentThread = msgs;
    const latest = msgs[msgs.length - 1];
    state.currentMessage = latest;
    const latestKey = msgKey(latest.mailbox, latest.uid, latest.accountId || acc);
    state.threadExpanded.add(latestKey);
    // 若用户点击的锚点邮件不是最新一封且已加载正文，也默认展开方便查看
    const anchor = msgs.find((x) => x.mailbox === mailboxName && x.uid === uid);
    if (anchor && anchor.bodyLoaded) {
      state.threadExpanded.add(msgKey(anchor.mailbox, anchor.uid, anchor.accountId || acc));
    }

    // 同步标记默认展开的未读邮件为已读
    for (const tm of msgs) {
      const tk = msgKey(tm.mailbox, tm.uid, tm.accountId || acc);
      if (state.threadExpanded.has(tk) && !tm.seen) {
        const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === tk);
        if (cached) cached.seen = true;
        markMessageReadSilent(tm, cached);
      }
    }
    syncThreadUnreadInList(msgs);
    renderList();
    renderThreadReading();
    return;
  }

  let m;
  try {
    const q = '?mailbox=' + encodeURIComponent(mailboxName) + '&uid=' + uid;
    m = await api.get('/api/accounts/' + acc + '/message' + q);
  } catch (e) {
    toast('打开邮件失败：' + e.message, 'error');
    renderReadingEmpty();
    return;
  }

  // 本地同步已读状态
  const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === key);
  if (cached && !cached.seen) cached.seen = true;
  renderList(); // 立即去掉未读加粗
  renderReading(m);
  markMessageReadSilent(m, cached);
}

function markMessageReadSilent(m, cached) {
  if (!m) return;
  const acc = m.accountId || (state.current ? state.current.id : 0);
  if (!m.seen) {
    m.seen = true;
    api.post('/api/accounts/' + acc + '/flags',
      { mailbox: m.mailbox, uids: [m.uid], op: 'read' }, IMAP_OP_TIMEOUT)
      .then(() => loadFolders())
      .catch((e) => {
        m.seen = false;
        if (cached) cached.seen = false;
        renderList();
        loadFolders();
        toast('标记已读失败：' + e.message, 'error');
        console.error('[openMessage] 标记已读失败：', e);
      });
  } else {
    loadFolders();
  }
}

function syncThreadUnreadInList(threadMsgs) {
  if (!Array.isArray(threadMsgs) || !threadMsgs.length) return;
  const stillUnread = threadMsgs.some((x) => !x.seen);
  const keySet = new Set(threadMsgs.map((x) => msgKey(x.mailbox, x.uid, x.accountId)));
  for (const lm of state.messages) {
    if (keySet.has(msgKey(lm.mailbox, lm.uid, lm.accountId))) {
      lm.threadUnread = stillUnread;
    }
  }
}

function renderReadingEmpty() {
  state.currentThread = null;
  state.currentMessage = null;
  document.body.classList.remove('reading-active');
  $('#reading').innerHTML =
    '<div class="reading-empty">' +
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round"><rect x="2" y="5" width="20" height="15" rx="3"/><path d="m3 8 9 7 9-7"/></svg>' +
    '<div class="re-title">选择一封邮件开始阅读</div>' +
    '<div class="re-sub">邮件在本地缓存，支持离线查看已同步的内容</div></div>';
}

function fmtAddrs(list) {
  if (!list || !list.length) return '';
  return list.map((a) => (a.name ? a.name + ' <' + a.addr + '>' : a.addr)).join(', ');
}

// goBackFromReading 窄屏下从阅读视图返回列表（邮件 / 通讯录共用）。
function goBackFromReading() {
  document.body.classList.remove('reading-active');
  if (state.mode === 'contacts') {
    state.contactOpen = null;
    renderContactList();
    return;
  }
  state.openKey = null;
  clearLastOpen();
  renderList();
}

function renderReading(m, opts) {
  state.currentMessage = m;
  const allowExtImg = (opts && opts.allowExtImg) || !state.blockExtImg ||
    (m.fromAddr && state.trustedSenders.has(m.fromAddr.toLowerCase()));
  const accId = m.accountId || (state.current ? state.current.id : 0);
  const sp = specialOfFolderName(m.mailbox, accId);
  const isDraft = sp === 'drafts' || m.draft;
  const inJunk = isJunkMailbox(m.mailbox, accId);

  const r = $('#reading');
  r.innerHTML = '';

  // 工具栏（新增：上一封/下一封、更多菜单：打印/导出.eml/查看原文/标记垃圾邮件）
  const bar = el('div', 'reading-toolbar');
  bar.innerHTML =
    `<button class="tool-btn reading-back" data-back title="返回列表">
       <svg viewBox="0 0 24 24" width="19" height="19" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6"/></svg>
     </button>
     ${isDraft ? `<button class="tool-btn" data-act="edit-draft" style="color:var(--brand-active);font-weight:600"><span>继续编辑草稿</span></button><span class="tool-sep"></span>` : ''}
     <button class="tool-btn" data-act="reply">${ICON.sent}<span>回复</span></button>
     <button class="tool-btn" data-act="replyAll">${ICON.replyAll}<span>回复全部</span></button>
     <button class="tool-btn" data-act="forward">${ICON.forward}<span>转发</span></button>
     <span class="tool-sep"></span>
     <button class="tool-btn" data-act="unread">${ICON.unread}<span>标为未读</span></button>
     <button class="tool-btn" data-act="move">${ICON.move}<span>移动到</span></button>
     <span class="tool-spacer"></span>
     <button class="tool-btn" data-act="prev" title="上一封 (k)">‹</button>
     <button class="tool-btn" data-act="next" title="下一封 (j)">›</button>
     <div class="reading-more-wrap">
       <button class="tool-btn" data-act="more-toggle" title="更多操作">⋯</button>
       <div class="reading-more-menu is-hidden" id="readingMoreMenu">
         <button type="button" data-act="print">打印邮件</button>
         <button type="button" data-act="export-eml">导出为 .eml</button>
         <button type="button" data-act="view-raw">查看邮件原文 / 头信息</button>
         <div class="rm-sep"></div>
         ${!inJunk ? `<button type="button" data-act="mark-junk">标记为垃圾邮件</button>` : `<button type="button" data-act="not-junk">移出垃圾箱</button>`}
       </div>
     </div>
     <button class="tool-btn is-danger" data-act="delete">
       ${ICON.trash}<span>${sp === 'trash' ? '彻底删除' : '删除'}</span>
     </button>`;
  r.appendChild(bar);

  // 检查是否需要拦截外部图片（/api/proxy?u=...）
  let bodyHtml = m.bodyHtml || '';
  let blockedImages = false;
  if (bodyHtml && !allowExtImg && /\/api\/proxy\?u=|https?:\/\//i.test(bodyHtml)) {
    const replaced = bodyHtml.replace(/(<img\b[^>]*?\bsrc\s*=\s*)(["'])((\/api\/proxy\?u=|https?:\/\/)[^"']+)\2/gi, (all, pre, q, url) => {
      blockedImages = true;
      return pre + q + 'data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7' + q + ' data-blocked-src=' + q + url + q;
    });
    if (blockedImages) bodyHtml = replaced;
  }

  // 日历邀请卡片
  let icsHTML = '';
  if (m.icsInvite) {
    const iv = m.icsInvite;
    icsHTML = `<div class="ics-card">
      <div class="ics-card-head">📅 日历会议邀请：${esc(iv.summary || '(无标题)')}</div>
      ${iv.start ? `<div class="ics-card-row"><strong>时间</strong>${esc(iv.start)}${iv.end ? ' — ' + esc(iv.end) : ''}</div>` : ''}
      ${iv.location ? `<div class="ics-card-row"><strong>地点</strong>${esc(iv.location)}</div>` : ''}
      ${iv.organizer ? `<div class="ics-card-row"><strong>组织者</strong>${esc(iv.organizer)}</div>` : ''}
      ${iv.description ? `<div class="ics-card-row"><strong>备注</strong>${esc(iv.description)}</div>` : ''}
    </div>`;
  }

  const draftBannerHTML = isDraft
    ? `<div class="draft-banner">
         <span>这是一封草稿，尚未发送。</span>
         <button type="button" class="btn-primary" style="padding:5px 12px;font-size:12.5px" data-act="edit-draft">继续编辑</button>
       </div>` : '';

  const imgBannerHTML = blockedImages
    ? `<div class="ext-img-banner">
         <span>已拦截外部远程图片以保护隐私。</span>
         <div class="ext-img-banner-acts">
           <button type="button" class="mini-btn" data-act="load-ext-img">加载本次图片</button>
           ${m.fromAddr ? `<button type="button" class="mini-btn" data-act="trust-sender">始终信任此发件人</button>` : ''}
         </div>
       </div>` : '';

  // 内容
  const inner = el('div', 'reading-scroll');
  inner.innerHTML = `<div class="reading-inner">
    ${draftBannerHTML}
    ${imgBannerHTML}
    <h1 class="reading-subject">${esc(m.subject || '(无主题)')}</h1>
    <div class="sender-block">
      ${avatarHTML(addrName(m), 'av-lg')}
      <div class="sender-meta">
        <div class="sender-line">
          <span class="sender-name">${esc(addrName(m))}</span>
          <span class="sender-addr">&lt;${esc(m.fromAddr)}&gt;</span>
        </div>
        <div class="sender-date">
          ${fmtFullTime(new Date(m.date))}
          <button type="button" class="add-contact-link" data-addcontact>
            <svg viewBox="0 0 24 24" width="12.5" height="12.5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M19 8v6M22 11h-6"/></svg>
            添加到通讯录
          </button>
        </div>
        <div class="addr-lines">
          <div class="addr-line">收件人：${esc(fmtAddrs(m.toList) || '(无)')}</div>
          ${m.ccList && m.ccList.length ? '<div class="addr-line">抄送：' + esc(fmtAddrs(m.ccList)) + '</div>' : ''}
        </div>
      </div>
      <button class="mi-star ${m.flagged ? 'is-on' : ''}" data-star="${esc(m.mailbox)}" title="星标">
        <svg viewBox="0 0 24 24" width="19" height="19" fill="currentColor"><path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5L12 17.3l-5.8 3.1 1.1-6.5L2.6 9.3l6.5-.9z"/><path d="M19.4 2.6l.55 1.45L21.4 4.6l-1.45.55-.55 1.45-.55-1.45L17.4 4.6l1.45-.55z" fill-opacity=".6"/></svg>
      </button>
    </div>

    ${icsHTML}
    ${renderAttChips(m)}

    <div class="mail-frame-wrap" id="frameWrap"></div>
  </div>`;
  r.appendChild(inner);

  // 发件人已在通讯录时，"添加到通讯录"按钮直接置为已添加态
  if (m.fromAddr) {
    api.get('/api/contacts/exists?email=' + encodeURIComponent(m.fromAddr))
      .then((res) => {
        const btn = inner.querySelector('[data-addcontact]');
        if (res && res.exists && btn) setContactBtnAdded(btn);
      })
      .catch(() => {});
  }

  // 正文：HTML 用沙箱 iframe，纯文本用 pre
  const wrap = inner.querySelector('#frameWrap');
  mountMailBody(wrap, bodyHtml, m.bodyText, inner);
}

// 复用正文渲染（单封阅读与会话卡片共用）：HTML 用沙箱 iframe 自动撑高，纯文本用 div。
function mountMailBody(wrap, bodyHtml, bodyText, scrollContainer) {
  if (!wrap) return;
  if (bodyHtml) {
    const frame = document.createElement('iframe');
    frame.className = 'mail-frame';
    frame.setAttribute('sandbox', 'allow-same-origin allow-popups allow-popups-to-escape-sandbox');
    frame.referrerPolicy = 'no-referrer';
    wrap.appendChild(frame);

    const initialDoc = frame.contentDocument;
    let boundDoc = null;
    let ro = null;
    let rafId = 0;
    let watchRafId = 0;

    const cleanup = () => {
      if (rafId) { cancelAnimationFrame(rafId); rafId = 0; }
      if (watchRafId) { cancelAnimationFrame(watchRafId); watchRafId = 0; }
      if (ro) { ro.disconnect(); ro = null; }
    };

    const resize = () => {
      if (!frame.isConnected) { cleanup(); return; }
      try {
        const doc = frame.contentDocument;
        if (!doc || !doc.documentElement) return;
        const prevScrollTop = scrollContainer ? scrollContainer.scrollTop : 0;
        frame.style.height = '0px';
        const h = Math.max(
          doc.documentElement.scrollHeight || 0,
          doc.body ? doc.body.scrollHeight : 0
        );
        if (h > 0) frame.style.height = h + 'px';
        if (scrollContainer && scrollContainer.scrollTop !== prevScrollTop) {
          scrollContainer.scrollTop = prevScrollTop;
        }
      } catch (_) {}
    };

    const scheduleResize = () => {
      if (rafId || !frame.isConnected) return;
      rafId = requestAnimationFrame(() => {
        rafId = 0;
        resize();
      });
    };

    const bindDoc = (force) => {
      if (!frame.isConnected) { cleanup(); return false; }
      let doc;
      try {
        doc = frame.contentDocument;
      } catch (_) {
        return false;
      }
      if (!doc || (!force && doc === initialDoc) || !doc.body) return false;
      if (doc === boundDoc) {
        scheduleResize();
        return true;
      }
      boundDoc = doc;

      doc.addEventListener('click', (e) => {
        const a = e.target.closest('a');
        if (a) { a.target = '_blank'; a.rel = 'noopener noreferrer'; }
      });

      const bindImages = () => {
        doc.querySelectorAll('img').forEach((im) => {
          if (im.dataset._vResizeBound || im.complete) return;
          im.dataset._vResizeBound = '1';
          im.addEventListener('load', scheduleResize, { once: true });
          im.addEventListener('error', scheduleResize, { once: true });
        });
      };

      if (doc.readyState === 'loading') {
        doc.addEventListener('DOMContentLoaded', () => {
          bindImages();
          resize();
        }, { once: true });
      }
      bindImages();

      if (typeof ResizeObserver !== 'undefined') {
        if (ro) ro.disconnect();
        ro = new ResizeObserver(scheduleResize);
        ro.observe(doc.body);
      }

      resize();
      return true;
    };

    const watchDoc = () => {
      watchRafId = 0;
      if (!frame.isConnected) { cleanup(); return; }
      if (!bindDoc(false)) {
        watchRafId = requestAnimationFrame(watchDoc);
      }
    };

    frame.addEventListener('load', () => {
      if (watchRafId) { cancelAnimationFrame(watchRafId); watchRafId = 0; }
      bindDoc(true);
      resize();
      setTimeout(resize, 200);
    });

    frame.srcdoc = bodyHtml;
    watchRafId = requestAnimationFrame(watchDoc);
  } else {
    wrap.appendChild(el('div', 'mail-text', esc(bodyText || '(这封邮件没有正文内容)')));
  }
}

function processExtImgHTML(m, allowExtImg) {
  let bodyHtml = m.bodyHtml || '';
  let blockedImages = false;
  if (bodyHtml && !allowExtImg && /\/api\/proxy\?u=|https?:\/\//i.test(bodyHtml)) {
    const replaced = bodyHtml.replace(/(<img\b[^>]*?\bsrc\s*=\s*)(["'])((\/api\/proxy\?u=|https?:\/\/)[^"']+)\2/gi, (all, pre, q, url) => {
      blockedImages = true;
      return pre + q + 'data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7' + q + ' data-blocked-src=' + q + url + q;
    });
    if (blockedImages) bodyHtml = replaced;
  }
  return { bodyHtml, blockedImages };
}

function renderICSCardHTML(m) {
  if (!m.icsInvite) return '';
  const iv = m.icsInvite;
  return `<div class="ics-card">
    <div class="ics-card-head">📅 日历会议邀请：${esc(iv.summary || '(无标题)')}</div>
    ${iv.start ? `<div class="ics-card-row"><strong>时间</strong>${esc(iv.start)}${iv.end ? ' — ' + esc(iv.end) : ''}</div>` : ''}
    ${iv.location ? `<div class="ics-card-row"><strong>地点</strong>${esc(iv.location)}</div>` : ''}
    ${iv.organizer ? `<div class="ics-card-row"><strong>组织者</strong>${esc(iv.organizer)}</div>` : ''}
    ${iv.description ? `<div class="ics-card-row"><strong>备注</strong>${esc(iv.description)}</div>` : ''}
  </div>`;
}

// 渲染会话时间线视图（右侧按时间正序旧 → 新展示全部往来邮件，支持单封折叠/展开、按需加载正文与单封操作）
function renderThreadReading() {
  const msgs = state.currentThread;
  if (!Array.isArray(msgs) || !msgs.length) { renderReadingEmpty(); return; }
  if (msgs.length === 1) { renderReading(msgs[0]); return; }

  const latest = msgs[msgs.length - 1];
  state.currentMessage = latest;
  const latestAcc = latest.accountId || (state.current ? state.current.id : 0);
  const sp = specialOfFolderName(latest.mailbox, latestAcc);
  const allExpanded = msgs.every((m) => state.threadExpanded.has(msgKey(m.mailbox, m.uid, m.accountId || latestAcc)));

  const r = $('#reading');
  const prevScroll = r.querySelector('.reading-scroll') ? r.querySelector('.reading-scroll').scrollTop : 0;
  r.innerHTML = '';

  const bar = el('div', 'reading-toolbar');
  bar.innerHTML =
    `<button class="tool-btn reading-back" data-back title="返回列表">
       <svg viewBox="0 0 24 24" width="19" height="19" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6"/></svg>
     </button>
     <button class="tool-btn" data-act="reply" title="回复最新一封">${ICON.sent}<span>回复</span></button>
     <button class="tool-btn" data-act="replyAll" title="回复全部">${ICON.replyAll}<span>回复全部</span></button>
     <button class="tool-btn" data-act="forward" title="转发最新一封">${ICON.forward}<span>转发</span></button>
     <span class="tool-sep"></span>
     <button class="tool-btn" data-act="${allExpanded ? 'thread-collapse-all' : 'thread-expand-all'}">
       <span>${allExpanded ? '折叠历史' : '全部展开'}</span>
     </button>
     <span class="tool-spacer"></span>
     <button class="tool-btn" data-act="prev" title="上一会话 (k)">‹</button>
     <button class="tool-btn" data-act="next" title="下一会话 (j)">›</button>
     <button class="tool-btn is-danger" data-act="delete" title="删除最新一封">
       ${ICON.trash}<span>${sp === 'trash' ? '彻底删除' : '删除'}</span>
     </button>`;
  r.appendChild(bar);

  const inner = el('div', 'reading-scroll');
  const container = el('div', 'reading-inner thread-reading-inner');

  const head = el('div', 'thread-head');
  const cleanSubj = (latest.subject || '(无主题)').replace(/^(\s*(re|fwd?|回复|转发|答复)\s*[:：]\s*)+/i, '').trim() || latest.subject || '(无主题)';
  const isDesc = state.threadOrder === 'desc';
  head.innerHTML = `<h1 class="reading-subject thread-subject">${esc(cleanSubj)}</h1>
    <div class="thread-head-meta">
      <span class="thread-count-pill">共 ${msgs.length} 封往来邮件</span>
      <div class="thread-order-switch" role="group" aria-label="往来邮件排序">
        <button type="button" class="tos-btn ${!isDesc ? 'is-active' : ''}" data-thread-order="asc" title="按时间从早到晚排列">正序</button>
        <button type="button" class="tos-btn ${isDesc ? 'is-active' : ''}" data-thread-order="desc" title="按时间从新到早排列">倒序</button>
      </div>
    </div>`;
  container.appendChild(head);

  const listWrap = el('div', 'thread-list');
  const pendingMounts = [];
  const orderIndices = msgs.map((_, i) => i);
  if (isDesc) orderIndices.reverse();

  orderIndices.forEach((idx) => {
    const m = msgs[idx];
    const accId = m.accountId || latestAcc;
    const key = msgKey(m.mailbox, m.uid, accId);
    const expanded = state.threadExpanded.has(key);
    const loading = state.threadLoading.has(key);
    const mSp = specialOfFolderName(m.mailbox, accId);
    const isSent = mSp === 'sent';
    const isDraft = mSp === 'drafts' || m.draft;
    const folderLabel = mailboxShortName(m.mailbox);
    const folderBadge = `<span class="thread-folder-tag ${isSent ? 'is-sent' : ''}">${esc(folderLabel)}</span>`;
    const unreadDot = !m.seen ? '<span class="thread-unread-dot" title="未读"></span>' : '';

    const card = el('article', 'thread-card ' + (expanded ? 'is-expanded' : 'is-collapsed') + (!m.seen ? ' is-unread' : ''));
    card.dataset.tkey = key;
    card.dataset.tidx = String(idx);

    if (!expanded) {
      card.innerHTML = `<div class="thread-card-summary" data-thread-toggle="${idx}">
        ${avatarHTML(addrName(m), 'av-sm')}
        <div class="tcs-main">
          <div class="tcs-top">
            <span class="tcs-sender">${esc(addrName(m))}</span>
            ${folderBadge}
            ${unreadDot}
            <span class="tcs-time">${esc(fmtListTime(new Date(m.date)))}</span>
          </div>
          <div class="tcs-preview">
            <span class="tcs-preview-text">${loading ? '正在加载邮件正文…' : esc(m.preview || '(无正文预览)')}</span>
            ${m.hasAttach ? ATT_ICON : ''}
          </div>
        </div>
        <span class="tcs-chevron" aria-hidden="true">▾</span>
      </div>`;
    } else {
      const allowExtImg = state.threadAllowExtImg.has(key) || !state.blockExtImg ||
        (m.fromAddr && state.trustedSenders.has(m.fromAddr.toLowerCase()));
      const { bodyHtml, blockedImages } = processExtImgHTML(m, allowExtImg);
      const draftBanner = isDraft
        ? `<div class="draft-banner">
             <span>这是一封草稿，尚未发送。</span>
             <button type="button" class="btn-primary" style="padding:5px 12px;font-size:12.5px" data-thread-act="edit-draft" data-tidx="${idx}">继续编辑</button>
           </div>` : '';
      const imgBanner = blockedImages
        ? `<div class="ext-img-banner">
             <span>已拦截外部远程图片以保护隐私。</span>
             <div class="ext-img-banner-acts">
               <button type="button" class="mini-btn" data-thread-act="load-ext-img" data-tidx="${idx}">加载本次图片</button>
               ${m.fromAddr ? `<button type="button" class="mini-btn" data-thread-act="trust-sender" data-tidx="${idx}">始终信任此发件人</button>` : ''}
             </div>
           </div>` : '';

      card.innerHTML = `<div class="thread-card-head" data-thread-toggle="${idx}" title="点击折叠此邮件">
        ${avatarHTML(addrName(m), 'av-md')}
        <div class="sender-meta">
          <div class="sender-line">
            <span class="sender-name">${esc(addrName(m))}</span>
            <span class="sender-addr">&lt;${esc(m.fromAddr)}&gt;</span>
            ${folderBadge}
            ${unreadDot}
          </div>
          <div class="sender-date">
            ${fmtFullTime(new Date(m.date))}
            ${m.fromAddr ? `<button type="button" class="add-contact-link" data-thread-act="add-contact" data-tidx="${idx}">
              <svg viewBox="0 0 24 24" width="12.5" height="12.5" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M19 8v6M22 11h-6"/></svg>
              添加到通讯录
            </button>` : ''}
          </div>
          <div class="addr-lines">
            <div class="addr-line">收件人：${esc(fmtAddrs(m.toList) || '(无)')}</div>
            ${m.ccList && m.ccList.length ? '<div class="addr-line">抄送：' + esc(fmtAddrs(m.ccList)) + '</div>' : ''}
          </div>
        </div>
        <div class="thread-card-tools">
          <button type="button" class="mi-star ${m.flagged ? 'is-on' : ''}" data-thread-act="star" data-tidx="${idx}" title="星标">
            <svg viewBox="0 0 24 24" width="17" height="17" fill="currentColor"><path d="M12 2.5l2.9 5.9 6.5.9-4.7 4.6 1.1 6.5L12 17.3l-5.8 3.1 1.1-6.5L2.6 9.3l6.5-.9z"/><path d="M19.4 2.6l.55 1.45L21.4 4.6l-1.45.55-.55 1.45-.55-1.45L17.4 4.6l1.45-.55z" fill-opacity=".6"/></svg>
          </button>
          <span class="tcs-chevron is-up" aria-hidden="true">▾</span>
        </div>
      </div>
      <div class="thread-card-body">
        ${draftBanner}
        ${imgBanner}
        ${renderICSCardHTML(m)}
        ${renderAttChips(m)}
        <div class="mail-frame-wrap thread-frame-wrap"></div>
        <div class="thread-card-actions">
          <button type="button" class="mini-btn" data-thread-act="reply" data-tidx="${idx}">回复</button>
          <button type="button" class="mini-btn" data-thread-act="replyAll" data-tidx="${idx}">回复全部</button>
          <button type="button" class="mini-btn" data-thread-act="forward" data-tidx="${idx}">转发</button>
          <span style="flex:1"></span>
          <button type="button" class="mini-btn" data-thread-act="view-raw" data-tidx="${idx}">原文</button>
          <button type="button" class="mini-btn" data-thread-act="export-eml" data-tidx="${idx}">导出 .eml</button>
          <button type="button" class="mini-btn is-danger" data-thread-act="delete" data-tidx="${idx}">${mSp === 'trash' ? '彻底删除' : '删除'}</button>
        </div>
      </div>`;

      pendingMounts.push({
        wrap: card.querySelector('.thread-frame-wrap'),
        bodyHtml,
        bodyText: m.bodyText,
        loading,
        bodyLoaded: m.bodyLoaded,
      });

      if (m.fromAddr) {
        const contactBtn = card.querySelector('[data-thread-act="add-contact"]');
        api.get('/api/contacts/exists?email=' + encodeURIComponent(m.fromAddr))
          .then((res) => { if (res && res.exists && contactBtn) setContactBtnAdded(contactBtn); })
          .catch(() => {});
      }
    }

    listWrap.appendChild(card);
  });

  container.appendChild(listWrap);
  inner.appendChild(container);
  r.appendChild(inner);

  for (const pm of pendingMounts) {
    if (pm.loading || !pm.bodyLoaded) {
      pm.wrap.innerHTML = '<div class="thread-body-loading"><span class="spinner" style="border-color:#cfe0dc;border-top-color:var(--brand);width:20px;height:20px"></span><span>正在加载邮件正文…</span></div>';
    } else {
      mountMailBody(pm.wrap, pm.bodyHtml, pm.bodyText, inner);
    }
  }

  if (prevScroll > 0) inner.scrollTop = prevScroll;
}

// 切换会话中某封邮件的展开/折叠状态，若尚未加载正文则按需拉取
async function toggleThreadCard(idx) {
  const msgs = state.currentThread;
  if (!Array.isArray(msgs) || idx < 0 || idx >= msgs.length) return;
  const m = msgs[idx];
  const acc = m.accountId || (state.current ? state.current.id : 0);
  const key = msgKey(m.mailbox, m.uid, acc);

  if (state.threadExpanded.has(key)) {
    state.threadExpanded.delete(key);
    renderThreadReading();
    return;
  }

  state.threadExpanded.add(key);
  if (!m.bodyLoaded) {
    state.threadLoading.add(key);
    renderThreadReading();
    try {
      const q = '?mailbox=' + encodeURIComponent(m.mailbox) + '&uid=' + m.uid;
      const full = await api.get('/api/accounts/' + acc + '/message' + q);
      if (state.currentThread && state.currentThread[idx]) {
        state.currentThread[idx] = full;
      }
      const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === key);
      if (cached && !cached.seen) cached.seen = true;
      markMessageReadSilent(full, cached);
      syncThreadUnreadInList(state.currentThread);
    } catch (e) {
      toast('加载邮件正文失败：' + e.message, 'error');
      state.threadExpanded.delete(key);
    } finally {
      state.threadLoading.delete(key);
    }
    renderList();
    renderThreadReading();
    return;
  }

  if (!m.seen) {
    const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === key);
    if (cached) cached.seen = true;
    markMessageReadSilent(m, cached);
    syncThreadUnreadInList(state.currentThread);
    renderList();
  }
  renderThreadReading();
}

async function expandAllThreadCards() {
  const msgs = state.currentThread;
  if (!Array.isArray(msgs) || !msgs.length) return;
  const toFetch = [];
  msgs.forEach((m, idx) => {
    const acc = m.accountId || (state.current ? state.current.id : 0);
    const key = msgKey(m.mailbox, m.uid, acc);
    state.threadExpanded.add(key);
    if (!m.bodyLoaded) {
      state.threadLoading.add(key);
      toFetch.push({ m, idx, acc, key });
    }
  });
  renderThreadReading();

  if (toFetch.length) {
    await Promise.all(toFetch.map(async ({ m, idx, acc, key }) => {
      try {
        const q = '?mailbox=' + encodeURIComponent(m.mailbox) + '&uid=' + m.uid;
        const full = await api.get('/api/accounts/' + acc + '/message' + q);
        if (state.currentThread && state.currentThread[idx]) {
          state.currentThread[idx] = full;
        }
        const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === key);
        if (cached && !cached.seen) cached.seen = true;
        markMessageReadSilent(full, cached);
      } catch (e) {
        toast('加载邮件正文失败：' + e.message, 'error');
      } finally {
        state.threadLoading.delete(key);
      }
    }));
    syncThreadUnreadInList(state.currentThread);
    renderList();
    renderThreadReading();
  }
}

async function threadCardAct(act, idx, btn) {
  const msgs = state.currentThread;
  if (!Array.isArray(msgs) || idx < 0 || idx >= msgs.length) return;
  const m = msgs[idx];
  const acc = m.accountId || (state.current ? state.current.id : 0);
  const key = msgKey(m.mailbox, m.uid, acc);

  try {
    if (act === 'reply') {
      openCompose('reply', m);
    } else if (act === 'replyAll') {
      openCompose('replyAll', m);
    } else if (act === 'forward') {
      await openCompose('forward', m);
    } else if (act === 'edit-draft') {
      await openCompose('draft', m);
    } else if (act === 'load-ext-img') {
      state.threadAllowExtImg.add(key);
      renderThreadReading();
    } else if (act === 'trust-sender') {
      if (m.fromAddr) {
        state.trustedSenders.add(m.fromAddr.toLowerCase());
        try { localStorage.setItem('varmail_trusted_senders', JSON.stringify([...state.trustedSenders])); } catch (_) {}
        toast('已将 ' + m.fromAddr + ' 加入信任名单', 'success');
        renderThreadReading();
      }
    } else if (act === 'view-raw') {
      openRawViewer(acc, m.mailbox, m.uid);
    } else if (act === 'export-eml') {
      const a = document.createElement('a');
      a.href = '/api/accounts/' + acc + '/raw?mailbox=' + encodeURIComponent(m.mailbox) + '&uid=' + m.uid + '&download=1';
      a.click();
    } else if (act === 'star') {
      await api.post('/api/accounts/' + acc + '/flags',
        { mailbox: m.mailbox, uids: [m.uid], op: m.flagged ? 'unstar' : 'star' }, IMAP_OP_TIMEOUT);
      m.flagged = !m.flagged;
      const cached = state.messages.find((x) => msgKey(x.mailbox, x.uid, x.accountId) === key);
      if (cached) cached.flagged = m.flagged;
      renderList();
      renderThreadReading();
    } else if (act === 'add-contact') {
      if (!m.fromAddr) return;
      await api.post('/api/contacts', { name: m.fromName || '', email: m.fromAddr });
      toast('已添加到通讯录', 'success');
      if (btn) setContactBtnAdded(btn);
    } else if (act === 'delete') {
      if (specialOfFolderName(m.mailbox, acc) === 'trash') {
        if (!window.confirm('邮件将被彻底删除，无法恢复。确定删除吗？')) return;
      }
      await api.post('/api/accounts/' + acc + '/delete',
        { mailbox: m.mailbox, uids: [m.uid] }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter((x) => msgKey(x.mailbox, x.uid, x.accountId) !== key);
      state.currentThread = state.currentThread.filter((x) => msgKey(x.mailbox, x.uid, x.accountId) !== key);
      state.threadExpanded.delete(key);
      loadAllFolders();
      if (!state.currentThread.length) {
        renderReadingEmpty();
      } else if (state.currentThread.length === 1) {
        renderReading(state.currentThread[0]);
      } else {
        const last = state.currentThread[state.currentThread.length - 1];
        state.threadExpanded.add(msgKey(last.mailbox, last.uid, last.accountId || acc));
        renderThreadReading();
      }
      renderList();
      toast('邮件已删除', 'success');
    }
  } catch (e) {
    toast(e.message, 'error');
  }
}

function isPreviewableAttachment(a) {
  const ct = String(a.contentType || '').toLowerCase();
  const fn = String(a.filename || '').toLowerCase();
  if (ct.startsWith('image/') || /\.(png|jpe?g|gif|webp|bmp|svg)$/.test(fn)) return 'image';
  if (ct === 'application/pdf' || /\.pdf$/.test(fn)) return 'pdf';
  if (ct.startsWith('text/') || /\.(txt|md|json|xml|csv|log|yml|yaml|js|ts|go|py|html|css|ics)$/.test(fn)) return 'text';
  return '';
}

function renderAttChips(m) {
  if (!m.attachments || !m.attachments.length) return '';
  const accId = m.accountId || (state.current ? state.current.id : 0);
  const zipHref = '/api/accounts/' + accId + '/attachments.zip?mailbox=' +
    encodeURIComponent(m.mailbox) + '&uid=' + m.uid;
  const bar = m.attachments.length >= 2
    ? `<div class="att-actions-bar"><span>共 ${m.attachments.length} 个附件</span><a class="mini-btn" style="text-decoration:none" href="${esc(zipHref)}">打包下载全部 (.zip)</a></div>`
    : '';
  const chips = m.attachments.map((a) => {
    const href = '/api/accounts/' + accId + '/attachment?mailbox=' +
      encodeURIComponent(m.mailbox) + '&uid=' + m.uid + '&part=' + encodeURIComponent(a.part) +
      '&_ts=' + Date.now();
    const pkind = isPreviewableAttachment(a);
    const previewBtn = pkind
      ? `<button type="button" class="att-preview-btn" data-att-preview="${esc(pkind)}" data-att-url="${esc(href + '&inline=1')}" data-att-dl="${esc(href)}" data-att-name="${esc(a.filename)}">预览</button>`
      : '';
    return `<div class="att-chip-wrap">
      <a class="att-chip" href="${esc(href)}" title="${esc(a.filename)}">
        <span class="att-ic">${ICON.folder}</span>
        <span class="att-chip-meta">
          <span class="att-chip-name">${esc(a.filename)}</span>
          <span class="att-chip-size">${fmtSize(a.size)}</span>
        </span>
        <span class="att-chip-dl">
          <svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><path d="M7 10l5 5 5-5"/><path d="M12 15V3"/></svg>
        </span>
      </a>
      ${previewBtn}
    </div>`;
  }).join('');
  return '<div class="att-section" style="flex-direction:column">' + bar + '<div style="display:flex;flex-wrap:wrap;gap:8px">' + chips + '</div></div>';
}

/* ---------------- 邮件单封操作 ---------------- */

async function toggleStar(mailboxName, uid, on) {
  try {
    await api.post('/api/accounts/' + state.current.id + '/flags',
      { mailbox: mailboxName, uids: [uid], op: on ? 'unstar' : 'star' }, IMAP_OP_TIMEOUT);
    const curId = state.current ? state.current.id : 0;
    const cached = state.messages.find(
      (x) => (x.accountId || curId) === curId && x.mailbox === mailboxName && x.uid === uid);
    if (cached) cached.flagged = !on;
    renderList();
  } catch (e) {
    toast(e.message, 'error');
  }
}

async function readingAct(act) {
  const k = parseOpenKey();
  if (!k) return;
  const { acc, mb, uid } = k;
  const m = state.currentMessage || state.messages.find(
    (x) => x.accountId === acc && x.mailbox === mb && x.uid === uid);

  const moreMenu = $('#readingMoreMenu');
  if (act === 'more-toggle') {
    if (moreMenu) moreMenu.classList.toggle('is-hidden');
    return;
  }
  if (moreMenu) moreMenu.classList.add('is-hidden');

  try {
    if (act === 'thread-expand-all') {
      await expandAllThreadCards();
    } else if (act === 'thread-collapse-all') {
      if (Array.isArray(state.currentThread) && state.currentThread.length) {
        const last = state.currentThread[state.currentThread.length - 1];
        const lAcc = last.accountId || (state.current ? state.current.id : 0);
        state.threadExpanded = new Set([msgKey(last.mailbox, last.uid, lAcc)]);
        renderThreadReading();
      }
    } else if (act === 'edit-draft') {
      await openCompose('draft', m);
    } else if (act === 'load-ext-img') {
      if (state.currentMessage) renderReading(state.currentMessage, { allowExtImg: true });
    } else if (act === 'trust-sender') {
      if (m && m.fromAddr) {
        state.trustedSenders.add(m.fromAddr.toLowerCase());
        try { localStorage.setItem('varmail_trusted_senders', JSON.stringify([...state.trustedSenders])); } catch (_) {}
        toast('已将 ' + m.fromAddr + ' 加入信任名单', 'success');
        if (state.currentMessage) renderReading(state.currentMessage, { allowExtImg: true });
      }
    } else if (act === 'prev' || act === 'next') {
      navigateMessage(act === 'next' ? 1 : -1);
    } else if (act === 'print') {
      printCurrentMessage(m);
    } else if (act === 'export-eml') {
      const a = document.createElement('a');
      a.href = '/api/accounts/' + acc + '/raw?mailbox=' + encodeURIComponent(mb) + '&uid=' + uid + '&download=1';
      a.click();
    } else if (act === 'view-raw') {
      openRawViewer(acc, mb, uid);
    } else if (act === 'mark-junk' || act === 'not-junk') {
      if (m) await mailContextAct(act, m, acc);
    } else if (act === 'reply') {
      openCompose('reply', m);
    } else if (act === 'replyAll') {
      openCompose('replyAll', m);
    } else if (act === 'forward') {
      await openCompose('forward', m);
    } else if (act === 'unread') {
      await api.post('/api/accounts/' + acc + '/flags',
        { mailbox: mb, uids: [uid], op: 'unread' }, IMAP_OP_TIMEOUT);
      const cached = state.messages.find((x) => x.accountId === acc && x.mailbox === mb && x.uid === uid);
      if (cached) cached.seen = false;
      renderList();
      renderReadingEmpty();
      loadAllFolders();
      toast('已标为未读', 'success');
    } else if (act === 'move') {
      const dest = await pickFolder('移动到哪个文件夹？', mb);
      if (!dest) return;
      await api.post('/api/accounts/' + acc + '/move',
        { mailbox: mb, uids: [uid], dest }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter(
        (x) => !(x.accountId === acc && x.mailbox === mb && x.uid === uid));
      renderList();
      renderReadingEmpty();
      loadAllFolders();
      toast('已移动到「' + mailboxShortName(dest) + '」', 'success');
    } else if (act === 'delete') {
      if (Array.isArray(state.currentThread) && state.currentThread.length > 1) {
        await threadCardAct('delete', state.currentThread.length - 1);
        return;
      }
      if (specialOfFolderName(mb, acc) === 'trash') {
        if (!window.confirm('邮件将被彻底删除，无法恢复。确定删除吗？')) return;
      }
      await api.post('/api/accounts/' + acc + '/delete',
        { mailbox: mb, uids: [uid] }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter(
        (x) => !(x.accountId === acc && x.mailbox === mb && x.uid === uid));
      renderList();
      renderReadingEmpty();
      loadAllFolders();
      toast('邮件已删除', 'success');
    }
  } catch (e) {
    toast(e.message, 'error');
  }
}

function navigateMessage(delta) {
  if (!state.messages.length) return;
  let navList = state.messages;
  if (state.threadMode && state.view.type !== 'search') {
    const seen = new Set();
    navList = [];
    for (const m of state.messages) {
      const norm = normalizeThreadSubject(m.subject);
      const gk = norm ? ((m.accountId || 0) + '|' + norm) : msgKey(m.mailbox, m.uid, m.accountId);
      if (!seen.has(gk)) {
        seen.add(gk);
        navList.push(m);
      }
    }
  }
  const k = parseOpenKey();
  let idx = k ? navList.findIndex((x) => {
    const xAcc = x.accountId || (state.current && state.current.id);
    if (xAcc === k.acc && x.mailbox === k.mb && x.uid === k.uid) return true;
    if (Array.isArray(state.currentThread)) {
      return state.currentThread.some((tm) => (tm.accountId || xAcc) === xAcc && tm.mailbox === x.mailbox && tm.uid === x.uid);
    }
    return false;
  }) : -1;
  const nextIdx = idx < 0 ? 0 : idx + delta;
  if (nextIdx < 0 || nextIdx >= navList.length) {
    toast(delta > 0 ? '已经是最后一封邮件' : '已经是第一封邮件');
    return;
  }
  const target = navList[nextIdx];
  const acc = target.accountId || (state.current ? state.current.id : 0);
  openMessage(target.mailbox, target.uid, acc);
}

function printCurrentMessage(m) {
  if (!m) return;
  const w = window.open('', '_blank', 'width=820,height=720');
  if (!w) { toast('请允许浏览器弹出打印窗口', 'error'); return; }
  const body = m.bodyHtml || ('<pre style="white-space:pre-wrap;font-family:inherit">' + esc(m.bodyText || '') + '</pre>');
  w.document.write(`<!doctype html><html><head><meta charset="utf-8"><title>${esc(m.subject || '邮件')}</title>
    <style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","Microsoft YaHei",sans-serif;padding:24px;color:#111;max-width:860px;margin:0 auto}
    h1{font-size:20px;margin:0 0 12px}.meta{font-size:13px;color:#555;border-bottom:1px solid #ddd;padding-bottom:12px;margin-bottom:18px;line-height:1.7}</style></head>
    <body><h1>${esc(m.subject || '(无主题)')}</h1>
    <div class="meta">发件人：${esc(addrName(m))} &lt;${esc(m.fromAddr)}&gt;<br>收件人：${esc(fmtAddrs(m.toList))}<br>时间：${esc(fmtFullTime(new Date(m.date)))}</div>
    <div>${body}</div></body></html>`);
  w.document.close();
  setTimeout(() => { w.focus(); w.print(); }, 350);
}

async function openRawViewer(acc, mb, uid) {
  $('#rawTitle').textContent = '邮件原文与邮件头';
  $('#rawPre').textContent = '正在加载邮件原文…';
  $('#rawModal').classList.remove('is-hidden');
  try {
    const res = await api.get('/api/accounts/' + acc + '/raw?mailbox=' + encodeURIComponent(mb) + '&uid=' + uid);
    $('#rawPre').textContent = (res && res.raw ? res.raw : '(空)') +
      (res && res.truncated ? '\n\n--- 原文超过 1MB，已截断显示；如需完整内容请使用「导出为 .eml」---' : '');
  } catch (e) {
    $('#rawPre').textContent = '加载失败：' + e.message;
  }
}

const previewZoom = {
  scale: 1,
  tx: 0,
  ty: 0,
  dragging: false,
  startX: 0,
  startY: 0,
  baseTx: 0,
  baseTy: 0,
};

function applyPreviewZoom() {
  const img = $('#previewBody img');
  const valBtn = $('#pzResetBtn');
  if (valBtn) valBtn.textContent = Math.round(previewZoom.scale * 100) + '%';
  if (!img) return;
  if (previewZoom.scale <= 1.001) {
    previewZoom.tx = 0;
    previewZoom.ty = 0;
    img.classList.remove('is-zoomed');
  } else {
    img.classList.add('is-zoomed');
  }
  img.style.transform = `translate(${previewZoom.tx}px, ${previewZoom.ty}px) scale(${previewZoom.scale})`;
}

function resetPreviewZoom() {
  previewZoom.scale = 1;
  previewZoom.tx = 0;
  previewZoom.ty = 0;
  previewZoom.dragging = false;
  applyPreviewZoom();
}

function setPreviewScale(next) {
  const clamped = Math.min(4, Math.max(0.25, Math.round(next * 100) / 100));
  previewZoom.scale = clamped;
  applyPreviewZoom();
}

async function openAttachmentPreview(kind, inlineUrl, dlUrl, filename) {
  $('#previewTitle').textContent = filename || '附件预览';
  $('#previewDownload').href = dlUrl;
  $('#previewDownload').download = filename || 'attachment';
  const body = $('#previewBody');
  const zoomBar = $('#previewZoomBar');
  body.classList.toggle('is-image', kind === 'image');
  if (zoomBar) zoomBar.classList.toggle('is-hidden', kind !== 'image');
  resetPreviewZoom();
  body.innerHTML = '<div style="color:var(--muted)">正在加载预览…</div>';
  $('#previewModal').classList.remove('is-hidden');
  if (kind === 'image') {
    body.innerHTML = `<img src="${esc(inlineUrl)}" alt="${esc(filename)}" draggable="false" />`;
    applyPreviewZoom();
  } else if (kind === 'pdf') {
    body.innerHTML = `<iframe src="${esc(inlineUrl)}" title="${esc(filename)}"></iframe>`;
  } else if (kind === 'text') {
    try {
      const resp = await fetch(inlineUrl);
      const txt = await resp.text();
      body.innerHTML = `<pre class="raw-pre" style="width:100%;height:100%;overflow:auto">${esc(txt.slice(0, 200000))}</pre>`;
    } catch (e) {
      body.innerHTML = `<div style="color:var(--danger)">预览失败：${esc(e.message)}</div>`;
    }
  }
}

/* =====================================================================
   写信
   ===================================================================== */

function parseAddrInput(s) {
  return s.split(/[,;，；、\n\r]+/)
    .map((x) => x.trim())
    .filter(Boolean);
}

function ensurePrefix(subject, re) {
  return new RegExp('^' + re + ':', 'i').test(subject) ? subject : re + ': ' + subject;
}

/* ---------------- 收件人输入（标签 + 自动补全，邮箱大师风格） ---------------- */

const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

let rfTo = null, rfCc = null, rfBcc = null;

class RecipientField {
  constructor(boxId) {
    this.box = document.getElementById(boxId);
    this.input = this.box.querySelector('.recip-input');
    this.items = [];   // {name, email, invalid}
    this.cands = [];
    this.activeIdx = -1;
    this.dd = null;
    this.timer = null;
    this.bind();
  }

  bind() {
    this.input.addEventListener('input', () => {
      clearTimeout(this.timer);
      this.timer = setTimeout(() => this.lookup(), 180);
    });
    this.input.addEventListener('keydown', (e) => this.onKey(e));
    this.input.addEventListener('blur', () => {
      // 延迟一点，让下拉项的 click 先处理
      setTimeout(() => { this.commitRaw(); this.closeDD(); }, 160);
    });
    this.box.addEventListener('click', (e) => {
      const x = e.target.closest('.rp-x');
      if (x) { this.removeAt(Number(x.dataset.idx)); return; }
      const ddItem = e.target.closest('.dd-item');
      if (ddItem && !ddItem.classList.contains('dd-create')) {
        this.pick(Number(ddItem.dataset.idx));
        return;
      }
      if (ddItem && ddItem.classList.contains('dd-create')) {
        this.commitRaw();
        return;
      }
      this.input.focus();
    });
  }

  clear() {
    this.items = [];
    this.box.querySelectorAll('.recip-pill').forEach((p) => p.remove());
    this.input.value = '';
    this.closeDD();
  }

  add(name, email) {
    email = String(email || '').trim().toLowerCase();
    if (!email || this.items.some((it) => it.email === email)) return;
    name = String(name || '').trim();
    this.items.push({ name, email, invalid: !EMAIL_RE.test(email) });
    this.renderPills();
  }

  removeAt(i) {
    this.items.splice(i, 1);
    this.renderPills();
  }

  renderPills() {
    this.box.querySelectorAll('.recip-pill').forEach((p) => p.remove());
    this.items.forEach((it, i) => {
      const label = it.name || it.email;
      const p = el('span', 'recip-pill' + (it.invalid ? ' is-invalid' : ''));
      p.title = it.name ? it.name + ' <' + it.email + '>' : it.email;
      p.innerHTML = `<span class="rp-av">${esc(label.charAt(0).toUpperCase())}</span>` +
        `<span class="rp-text">${esc(label)}</span>` +
        `<button type="button" class="rp-x" data-idx="${i}" tabindex="-1">&times;</button>`;
      this.box.insertBefore(p, this.input);
    });
  }

  async lookup() {
    const q = this.input.value.trim();
    if (!q) { this.closeDD(); return; }
    try {
      const list = await api.get('/api/contacts/suggest?q=' + encodeURIComponent(q));
      this.cands = list.filter((c) => !this.items.some((it) => it.email === c.email.toLowerCase()));
      this.activeIdx = -1;
      this.renderDD(q);
    } catch (_) { this.cands = []; this.closeDD(); }
  }

  renderDD(q) {
    this.closeDD();
    const dd = el('div', 'recip-dd');
    if (this.cands.length) {
      dd.innerHTML = this.cands.map((c, i) => {
        const nm = c.name || c.email.split('@')[0];
        const tag = c.source === 'carddav'
          ? '<span class="dd-tag">邮箱</span>'
          : (c.source === 'auto' ? '<span class="dd-tag dd-tag-auto">自动</span>' : '');
        return `<div class="dd-item" data-idx="${i}">
          ${avatarHTML(nm, 'av-sm')}
          <div class="dd-meta">
            <span class="dd-name">${esc(nm)} ${tag}</span>
            <span class="dd-email">${esc(c.email)}</span>
          </div>
        </div>`;
      }).join('');
      this.activeIdx = 0;
      dd.firstChild.classList.add('is-active');
    } else if (EMAIL_RE.test(q)) {
      dd.innerHTML = `<div class="dd-item dd-create" data-idx="-1">
        <span class="dd-create-ic">@</span>
        <div class="dd-meta"><span class="dd-name">使用邮箱地址 ${esc(q)}</span></div>
      </div>`;
      this.activeIdx = 0;
    } else {
      this.dd = null;
      return;
    }
    this.dd = dd;
    this.box.appendChild(dd);
  }

  closeDD() {
    if (this.dd) { this.dd.remove(); this.dd = null; }
  }

  moveActive(delta) {
    const n = this.cands.length;
    if (!n || !this.dd) return;
    this.activeIdx = (this.activeIdx + delta + n) % n;
    this.dd.querySelectorAll('.dd-item').forEach((d, i) =>
      d.classList.toggle('is-active', i === this.activeIdx));
  }

  pick(i) {
    const c = this.cands[i];
    if (!c) return;
    this.add(c.name, c.email);
    this.input.value = '';
    this.closeDD();
    this.input.focus();
  }

  commitRaw() {
    const text = this.input.value.trim();
    if (!text) return;
    parseAddrInput(text).forEach((p) => {
      const mm = p.match(/^(.*?)<\s*([^<>]+?)\s*>$/);
      if (mm) { this.add(mm[1].trim(), mm[2].trim()); return; }
      this.add('', p);
    });
    this.input.value = '';
  }

  onKey(e) {
    if (this.dd && this.cands.length) {
      if (e.key === 'ArrowDown') { e.preventDefault(); this.moveActive(1); return; }
      if (e.key === 'ArrowUp') { e.preventDefault(); this.moveActive(-1); return; }
    }
    if (e.key === 'Enter' || e.key === 'Tab') {
      if (this.dd && this.activeIdx >= 0) {
        const c = this.cands[this.activeIdx];
        if (c) { e.preventDefault(); this.pick(this.activeIdx); return; }
        if (this.dd.querySelector('.dd-create')) { e.preventDefault(); this.commitRaw(); return; }
      }
      if (this.input.value.trim()) { e.preventDefault(); this.commitRaw(); }
      return;
    }
    if (e.key === ',' || e.key === ';' || e.key === '，' || e.key === '；') {
      if (this.input.value.trim()) { e.preventDefault(); this.commitRaw(); }
      return;
    }
    if (e.key === 'Backspace' && !this.input.value && this.items.length) {
      this.removeAt(this.items.length - 1);
    }
  }

  values() {
    return this.items.filter((it) => !it.invalid).map((it) =>
      it.name ? it.name + ' <' + it.email + '>' : it.email);
  }

  focus() { this.input.focus(); }
}

// renderFromPicker 渲染发件人下拉组件
function renderFromPicker() {
  const acc = state.composeAccount;
  const label = acc.remark || acc.email;
  // 发件人头像配色跟随该账号的主题色（与侧边栏账号头像一致）
  const cFrom = accColor(acc);
  const fromAvatar = $('#cFromAvatar');
  fromAvatar.textContent = (label.charAt(0) || '?').toUpperCase();
  fromAvatar.style.background = cFrom.bg;
  fromAvatar.style.color = cFrom.fg;
  $('#cFromText').textContent = label;

  const dd = $('#cFromDropdown');
  dd.innerHTML = state.accounts.map((a) => {
    const l = a.remark || a.email;
    const ch = (l.charAt(0) || '?').toUpperCase();
    const c = accColor(a);
    const isActive = a.id === acc.id;
    return '<div class="from-option' + (isActive ? ' active' : '') + '" data-acc="' + a.id + '">' +
      '<span class="from-avatar" style="background:' + c.bg + ';color:' + c.fg + '">' + esc(ch) + '</span>' +
      '<div class="from-option-info">' +
        '<div class="from-option-name">' + esc(l) + '</div>' +
        '<div class="from-option-email">' + esc(a.email) + '</div>' +
      '</div>' +
      '<svg class="from-option-check" viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="M20 6 9 17l-5-5"/></svg>' +
    '</div>';
  }).join('');
}

function toggleFromDropdown() {
  const dd = $('#cFromDropdown');
  const trigger = $('#cFromTrigger');
  const open = dd.classList.toggle('is-hidden') === false;
  trigger.classList.toggle('open', open);
  if (open) {
    dd.querySelectorAll('.from-option').forEach((opt) => {
      opt.onclick = () => {
        const accId = parseInt(opt.dataset.acc, 10);
        const acc = state.accounts.find((a) => a.id === accId);
        if (acc) {
          state.composeAccount = acc;
          renderFromPicker();
          updateComposeSignature();
        }
        closeFromDropdown();
      };
    });
  }
}
function closeFromDropdown() {
  $('#cFromDropdown').classList.add('is-hidden');
  $('#cFromTrigger').classList.remove('open');
}

/* ---------------- CKEditor 5 富文本编辑器（写信） ---------------- */

// 编辑器实例（懒创建，写信窗首次打开时初始化，之后复用）
let ckEditor = null;
let ckCreating = null;

// ensureComposeEditor 创建（或复用）写信窗口中的 CKEditor 实例。
function ensureComposeEditor() {
  if (ckEditor) return Promise.resolve(ckEditor);
  if (ckCreating) return ckCreating;
  ckCreating = (async () => {
    const C = window.CKEDITOR;
    if (!C) throw new Error('编辑器组件未加载，请检查网络后刷新');
    const editor = await C.ClassicEditor.create(document.querySelector('#editor'), {
      licenseKey: 'GPL', // 使用 GPL 开源版本
      plugins: [
        C.Essentials, C.Paragraph,
        C.Bold, C.Italic, C.Underline, C.Strikethrough, C.Font,
        C.Alignment, C.List, C.Indent, C.IndentBlock,
        C.Link, C.BlockQuote, C.HorizontalLine, C.RemoveFormat,
        C.Table, C.TableToolbar, C.TableProperties, C.TableCellProperties,
        C.PasteFromOffice, C.GeneralHtmlSupport,
      ],
      toolbar: {
        items: [
          'undo', 'redo', '|',
          'bold', 'italic', 'underline', 'strikethrough', '|',
          'fontFamily', 'fontSize', 'fontColor', 'fontBackgroundColor', '|',
          'alignment', 'bulletedList', 'numberedList', 'outdent', 'indent', '|',
          'link', 'insertTable', 'blockQuote', 'horizontalLine', '|',
          'removeFormat',
        ],
        shouldNotGroupWhenFull: true, // 窄窗换行显示，不收进溢出菜单
      },
      table: {
        contentToolbar: ['tableColumn', 'tableRow', 'mergeTableCells', 'toggleTableCaption'],
      },
      fontFamily: {
        supportAllValues: true,
        options: [
          { title: '默认字体', model: undefined },
          '宋体, SimSun, serif',
          '微软雅黑, Microsoft YaHei, sans-serif',
          '黑体, SimHei, sans-serif',
          '楷体, KaiTi, serif',
          '仿宋, FangSong, serif',
          'Arial, Helvetica, sans-serif',
          'Times New Roman, Times, serif',
          'Courier New, Courier, monospace',
        ],
      },
      fontSize: {
        supportAllValues: true,
        options: [9, 10, 10.5, 11, 12, 14, 16, 18, 20, 24, 28],
      },
      // 通用 HTML 支持：最大程度保留 Word/Excel/网页粘贴的原始标签、类名与内联样式
      htmlSupport: {
        allow: [{ name: /.*/, attributes: true, classes: true, styles: true }],
      },
    });

    // 粘贴预处理（view.document clipboardInput，最早阶段，data.content 还是原始 HTML 字符串）：
    // 1. 纯文本粘贴（无 text/html）保留行首缩进空格，不被浏览器的空白折叠吞掉；
    // 2. 富文本粘贴把 Office/网页 <style> 里的类规则内联化，并统一替换 windowtext 为 #000000，
    //    完整保留外部字体、字号、颜色、背景、边框与排版。
    editor.editing.view.document.on('clipboardInput', (evt, data) => {
      if (typeof data.content !== 'string') return;
      const dt = data.dataTransfer;
      const rawHtml = dt ? (dt.getData('text/html') || '') : '';
      if (!rawHtml) {
        data.content = data.content.replace(/(<p>|<br\s*\/?>)([ ]+)/gi,
          (_, tag, sp) => tag + '&nbsp;'.repeat(sp.length));
        return;
      }
      let next = data.content;
      if (/<style/i.test(next)) next = inlineOfficeStyles(next);
      if (/windowtext/i.test(next)) next = next.replace(/windowtext/gi, '#000000');
      data.content = next;
    }, { priority: 'highest' });

    // 粘贴兜底：仅当剪贴板明确带有电子表格（Excel/WPS ET）标记且 HTML 不含 <table> 时，
    // 才尝试用矩形 TSV 重建表格；普通带换行的纯文本或非表格富文本一律保持原样，绝不误建表格。
    try {
      editor.plugins.get('ClipboardPipeline').on('inputTransformation', (evt, data) => {
        const dt = data.dataTransfer;
        if (!dt) return;
        const html = dt.getData('text/html') || '';
        if (!html || /<table/i.test(html) || !isSpreadsheetClipboardHTML(html)) return;
        const tableHTML = buildTableFromPlainText(dt.getData('text/plain') || '');
        if (tableHTML) data.content = editor.data.htmlProcessor.toView(tableHTML);
      }, { priority: 'high' });
    } catch (_) { /* 兜底失效不影响正常编辑 */ }

    ckEditor = editor;
    ckCreating = null;
    return editor;
  })().catch((e) => { ckCreating = null; throw e; });
  return ckCreating;
}

// isSpreadsheetClipboardHTML 判断剪贴板 HTML 是否明确来自电子表格（Excel / WPS ET）且不含 <table>。
function isSpreadsheetClipboardHTML(html) {
  if (!html) return false;
  if (/Word\.Document|urn:schemas-microsoft-com:office:word/i.test(html)) return false;
  return /urn:schemas-microsoft-com:office:excel|Excel\.Sheet|ET\.Sheet|ProgId\s*=\s*["']?ET\.Sheet|xmlns:x=|\.xl\d+\s*\{/i.test(html);
}

// inlineOfficeStyles 把剪贴板 HTML 的 <style> 类/元素规则内联到元素 style 属性。
// CKEditor/PasteFromOffice 不解析 <style> 中的类（Excel/WPS 的颜色、Word/网页的样式多以此定义），
// 内联后再交给编辑器即可完整保留原始颜色、字号、字体与边框。返回新的 HTML 字符串。
function inlineOfficeStyles(html) {
  if (!/<style/i.test(html)) return html;
  const doc = new DOMParser().parseFromString(html, 'text/html');
  const rules = [];
  doc.querySelectorAll('style').forEach((styleEl) => {
    const css = styleEl.textContent
      .replace(/<!--|-->/g, '')
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/@(?:page|font-face|keyframes|-webkit-keyframes)\b[^{]*\{[^{}]*(?:\{[^{}]*\}[^{}]*)*\}/gi, '')
      .replace(/@media\s+print\b[^{]*\{(?:[^{}]|\{[^{}]*\})*\}/gi, '');
    const ruleRe = /([^{}]+)\{([^{}]*)\}/g;
    let rm;
    while ((rm = ruleRe.exec(css)) !== null) {
      const selPart = rm[1].trim();
      const props = rm[2].trim();
      if (!props || selPart.startsWith('@')) continue;
      selPart.split(',').forEach((selRaw) => {
        const sel = selRaw.trim();
        if (!sel || /::|:(?:hover|active|focus|visited|before|after)\b/i.test(sel)) return;
        const simple = sel.split(/[\s>+~]+/).pop();
        rules.push({ sel, simple, props: props.replace(/windowtext/gi, '#000000') });
      });
    }
  });
  if (!rules.length) return html;

  const matchSimple = (sel, el) => {
    const tag = el.tagName.toLowerCase();
    if (/^\.[\w-]+$/.test(sel)) return el.classList.contains(sel.slice(1));
    if (/^[a-z0-9]+\.[\w-]+$/i.test(sel)) {
      const dot = sel.indexOf('.');
      return tag === sel.slice(0, dot).toLowerCase() &&
        el.classList.contains(sel.slice(dot + 1));
    }
    if (/^[a-z0-9]+$/i.test(sel)) return tag === sel.toLowerCase();
    return false;
  };

  doc.querySelectorAll('*').forEach((el) => {
    const matched = [];
    for (const r of rules) {
      let ok = false;
      try { ok = el.matches(r.sel); } catch (_) { ok = matchSimple(r.simple, el); }
      if (ok) matched.push(r.props);
    }
    if (matched.length) {
      // 元素原有内联样式优先（同名属性后者覆盖）
      const existing = el.getAttribute('style') || '';
      el.setAttribute('style', matched.join(';') + (existing ? ';' + existing : ''));
    }
  });

  // CKEditor 只导入 <body> 的子节点，会把 <body> 上的样式丢掉；把可继承文字样式传给直接子元素
  if (doc.body) {
    const bodyStyle = doc.body.getAttribute('style') || '';
    const inheritDecls = [];
    bodyStyle.split(';').forEach((d) => {
      const i = d.indexOf(':');
      if (i <= 0) return;
      const prop = d.slice(0, i).trim().toLowerCase();
      if (prop === 'color' || prop === 'font-family' || prop === 'font-size' || prop === 'line-height') {
        inheritDecls.push(prop + ':' + d.slice(i + 1).trim());
      }
    });
    if (inheritDecls.length) {
      const inheritCSS = inheritDecls.join(';');
      Array.from(doc.body.children).forEach((child) => {
        const tag = child.tagName.toLowerCase();
        if (tag === 'style' || tag === 'script') return;
        const ex = child.getAttribute('style') || '';
        child.setAttribute('style', inheritCSS + (ex ? ';' + ex : ''));
      });
    }
  }
  return '<html>' + doc.documentElement.innerHTML + '</html>';
}

// parseTSV 解析 Excel/WPS 复制的 TSV 文本：Tab 分列、换行分行；
// 双引号包裹的单元格内可含 Tab/换行，内部 "" 表示字面引号。返回二维数组。
function parseTSV(text) {
  const rows = [];
  let row = [];
  let field = '';
  let inQuotes = false;
  let s = text;
  if (s.charCodeAt(0) === 0xFEFF) s = s.slice(1); // 去 BOM
  for (let i = 0; i < s.length; i++) {
    const ch = s[i];
    if (inQuotes) {
      if (ch === '"') {
        if (s[i + 1] === '"') { field += '"'; i++; }
        else inQuotes = false;
      } else {
        field += ch;
      }
    } else if (ch === '"') {
      inQuotes = true;
    } else if (ch === '\t') {
      row.push(field); field = '';
    } else if (ch === '\n' || ch === '\r') {
      if (ch === '\r' && s[i + 1] === '\n') i++;
      row.push(field); field = '';
      rows.push(row); row = [];
    } else {
      field += ch;
    }
  }
  if (field.length || row.length) { row.push(field); rows.push(row); }
  return rows.filter((r) => r.some((c) => c.trim().length));
}

// buildTableFromPlainText 用严格矩形 TSV 纯文本重建表格（仅用于电子表格兜底）。
// 要求至少 2 行且每行列数完全一致（>= 2），防止普通带 Tab/换行的文本误触发。
function buildTableFromPlainText(plain) {
  const rows = parseTSV(plain);
  if (!rows || rows.length < 2) return '';
  const cols = rows[0].length;
  if (cols < 2 || rows.some((r) => r.length !== cols)) return '';
  if (rows.every((r) => !r[0].trim())) return '';
  const ZW = new RegExp('[\\u200B-\\u200D\\uFEFF]', 'g');
  const cellHTML = (c) => esc(c.replace(ZW, '').replace(/\r/g, '')).replace(/\n/g, '<br>');
  const cellStyle = 'border:1px solid #b6bfc8;padding:3px 8px;vertical-align:top;';
  const headStyle = cellStyle + 'background:#f2f4f7;font-weight:bold;text-align:center;';
  const body = rows.map((r, i) => {
    const tag = i === 0 ? 'th' : 'td';
    const style = i === 0 ? headStyle : cellStyle;
    return '<tr>' + r.map((c) =>
      '<' + tag + ' style="' + style + '">' + cellHTML(c) + '</' + tag + '>').join('') + '</tr>';
  }).join('');
  return '<table style="border-collapse:collapse;margin:4px 0">' + body + '</table>';
}

// updateComposeSignature 切换发件邮箱后更新编辑器中的签名
function updateComposeSignature() {
  if (!ckEditor) return; // 编辑器尚未初始化时，openCompose 会直接带上新签名
  const acc = state.composeAccount;
  const newSig = acc.signature && acc.signature.trim() ? signatureHTML(acc.signature) : '';
  let html = ckEditor.getData();
  // 匹配签名块及其前面的最多两个换行（签名始终位于正文末尾）
  const sigRe = /(?:<br\s*\/?>\s*){0,2}<div class="c-signature">[\s\S]*?<\/div>\s*$/i;
  if (newSig && sigRe.test(html)) {
    html = html.replace(sigRe, '<br><br>' + newSig);
  } else if (newSig) {
    html = html + '<br><br>' + newSig;
  } else {
    html = html.replace(sigRe, '');
  }
  ckEditor.setData(html);
}

async function openCompose(mode, m) {
  state.composeMode = mode;
  state.composeFiles = [];
  state.composeDraftSource = null;
  state.composeDirty = false;
  state.composeMinimized = false;
  $('#composeDock').classList.add('is-hidden');
  $('#composeAutoStatus').textContent = '';

  const targetAcc = (m && m.accountId && state.accounts.find((a) => a.id === m.accountId)) || state.current;
  state.composeAccount = targetAcc || state.accounts[0];

  const cw = document.querySelector('#composeModal .compose-window');
  cw.classList.remove('is-maximized');
  cw.style.right = cw.style.bottom = '';
  if (window.innerWidth > 640) {
    cw.style.left = '25vw';
    cw.style.top = '10vh';
    cw.style.width = '50vw';
    cw.style.height = '80vh';
  } else {
    cw.style.left = cw.style.top = '';
    cw.style.width = cw.style.height = '';
  }

  renderFromPicker();

  rfTo.clear();
  rfCc.clear();
  rfBcc.clear();
  $('#cSubject').value = '';
  $('#ccRow').classList.add('is-hidden');
  $('#bccRow').classList.add('is-hidden');
  renderComposeAtts();

  // 先显示弹窗：CKEditor 需要容器可见时初始化
  $('#composeModal').classList.remove('is-hidden');

  let bodyHTML = '';
  const self = (state.composeAccount.email || '').toLowerCase();
  const stripSelf = (list) => list.filter((a) => a.addr.toLowerCase() !== self);

  const sigHTML = state.composeAccount.signature && state.composeAccount.signature.trim()
    ? '<br><br>' + signatureHTML(state.composeAccount.signature)
    : '';

  if (mode === 'new') {
    $('#composeTitle').textContent = '写邮件';
    bodyHTML = sigHTML;
  } else if (mode === 'draft' && m) {
    $('#composeTitle').textContent = '编辑草稿';
    state.composeDraftSource = {
      accountId: state.composeAccount.id,
      mailbox: m.mailbox,
      uid: m.uid,
    };
    (m.toList || []).forEach((a) => rfTo.add(a.name, a.addr));
    if (m.ccList && m.ccList.length) {
      m.ccList.forEach((a) => rfCc.add(a.name, a.addr));
      $('#ccRow').classList.remove('is-hidden');
    }
    $('#cSubject').value = m.subject || '';
    bodyHTML = m.bodyHtml || (m.bodyText ? esc(m.bodyText).replace(/\r?\n/g, '<br>') : '');
    if (m.attachments && m.attachments.length) {
      toast('正在加载草稿附件…');
      for (const a of m.attachments) {
        const href = '/api/accounts/' + state.composeAccount.id + '/attachment?mailbox=' +
          encodeURIComponent(m.mailbox) + '&uid=' + m.uid + '&part=' + encodeURIComponent(a.part) +
          '&_ts=' + Date.now();
        try {
          const resp = await fetch(href);
          const blob = await resp.blob();
          state.composeFiles.push(new File([blob], a.filename, { type: a.contentType || blob.type }));
        } catch (_) {}
      }
      renderComposeAtts();
    }
  } else if (mode === 'reply' || mode === 'replyAll') {
    $('#composeTitle').textContent = mode === 'reply' ? '回复' : '回复全部';
    rfTo.add(m.fromName, m.fromAddr);
    let ccList = [];
    if (mode === 'replyAll') {
      stripSelf(m.toList || []).forEach((a) => {
        if (a.addr.toLowerCase() !== (m.fromAddr || '').toLowerCase()) rfTo.add(a.name, a.addr);
      });
      ccList = stripSelf(m.ccList || []);
    }
    if (ccList.length) {
      ccList.forEach((a) => rfCc.add(a.name, a.addr));
      $('#ccRow').classList.remove('is-hidden');
    }
    $('#cSubject').value = ensurePrefix(m.subject || '', 'Re');
    bodyHTML = sigHTML + replyQuoteHTML(m);
  } else if (mode === 'forward') {
    $('#composeTitle').textContent = '转发';
    $('#cSubject').value = ensurePrefix(m.subject || '', 'Fw');
    bodyHTML = sigHTML + forwardQuoteHTML(m);
    if (m.attachments && m.attachments.length) {
      toast('正在附带原邮件附件…');
      for (const a of m.attachments) {
        const href = '/api/accounts/' + state.composeAccount.id + '/attachment?mailbox=' +
          encodeURIComponent(m.mailbox) + '&uid=' + m.uid + '&part=' + encodeURIComponent(a.part) +
          '&_ts=' + Date.now();
        try {
          const resp = await fetch(href);
          const blob = await resp.blob();
          const file = new File([blob], a.filename, { type: a.contentType || blob.type });
          state.composeFiles.push(file);
        } catch (_) {}
      }
      renderComposeAtts();
    }
  }

  let ed;
  try {
    ed = await ensureComposeEditor();
  } catch (e) {
    toast('编辑器加载失败：' + e.message, 'error');
    return;
  }
  ed.setData(bodyHTML);
  state.composeDirty = false;
  if (!ed._vDirtyBound) {
    ed._vDirtyBound = true;
    ed.model.document.on('change:data', () => { state.composeDirty = true; });
  }
  startComposeAutosave();

  setTimeout(() => {
    if (mode === 'new') {
      rfTo.focus();
    } else {
      ed.model.change((writer) => {
        writer.setSelection(ed.model.document.getRoot(), 0);
      });
      ed.editing.view.focus();
    }
  }, 60);
}

// openFeedbackCompose 打开问题反馈的写信窗口：收件人与主题固定，
// 发件账号固定为当前账号列表的第一个邮箱。
async function openFeedbackCompose() {
  if (!state.accounts || !state.accounts.length) {
    toast('请先添加邮箱账号后再反馈问题', 'error');
    return;
  }
  await openCompose('new');
  state.composeAccount = state.accounts[0];
  renderFromPicker();
  rfTo.clear();
  rfTo.add('', 'code_farm@outlook.com');
  $('#cSubject').value = '万脉邮箱问题反馈';
  // 正文重置为第一个账号的签名（openCompose 已按原先选中账号填过一次）
  try {
    const ed = await ensureComposeEditor();
    const sig = state.composeAccount.signature && state.composeAccount.signature.trim()
      ? '<br><br>' + signatureHTML(state.composeAccount.signature)
      : '';
    ed.setData(sig);
  } catch (_) { /* 编辑器已就绪，忽略 */ }
}

// signatureHTML 支持富文本 HTML 签名与传统纯文本签名。
function signatureHTML(sig) {
  sig = (sig || '').trim();
  if (!sig) return '';
  if (/<[a-z][\s\S]*>/i.test(sig)) {
    return '<div class="c-signature">' + sig + '</div>';
  }
  return '<div class="c-signature">' + esc(sig).replace(/\r?\n/g, '<br>') + '</div>';
}

function replyQuoteHTML(m) {
  const head = '在 ' + fmtFullTime(new Date(m.date)) + '，' +
    esc(addrName(m)) + ' &lt;' + esc(m.fromAddr) + '&gt; 写道：<br><br>';
  let body;
  if (m.bodyHtml) body = m.bodyHtml;
  else body = esc(m.bodyText || '').replace(/\r?\n/g, '<br>');
  return '<br><br>' + head + '<blockquote>' + body + '</blockquote>';
}

function forwardQuoteHTML(m) {
  const rows = [
    '发件人：' + esc(addrName(m)) + ' &lt;' + esc(m.fromAddr) + '&gt;',
    '发送时间：' + esc(fmtFullTime(new Date(m.date))),
    '主题：' + esc(m.subject || ''),
    '收件人：' + esc(fmtAddrs(m.toList)),
  ];
  let body;
  if (m.bodyHtml) body = m.bodyHtml;
  else body = esc(m.bodyText || '').replace(/\r?\n/g, '<br>');
  return '<br>---------- 转发邮件 ----------<br>' + rows.join('<br>') +
    '<br><br><blockquote>' + body + '</blockquote>';
}

function stopComposeAutosave() {
  if (state.composeAutoTimer) {
    clearInterval(state.composeAutoTimer);
    state.composeAutoTimer = null;
  }
}

function startComposeAutosave() {
  stopComposeAutosave();
  state.composeAutoTimer = setInterval(() => {
    if (!state.composeDirty || !state.composeAccount) return;
    if ($('#composeModal').classList.contains('is-hidden') && !state.composeMinimized) return;
    submitDraft(true);
  }, 45000);
}

function minimizeCompose() {
  state.composeMinimized = true;
  $('#composeModal').classList.add('is-hidden');
  const subj = ($('#cSubject').value || '').trim();
  $('#composeDockTitle').textContent = subj ? '草稿：' + subj : '写邮件（已最小化）';
  $('#composeDock').classList.remove('is-hidden');
}

function restoreCompose() {
  state.composeMinimized = false;
  $('#composeDock').classList.add('is-hidden');
  $('#composeModal').classList.remove('is-hidden');
}

function toggleMaximizeCompose() {
  const cw = document.querySelector('#composeModal .compose-window');
  if (cw) cw.classList.toggle('is-maximized');
}

function closeCompose(force) {
  if (!force && state.composeDirty) {
    if (!window.confirm('邮件尚未发送，确定关闭并丢弃未保存的更改吗？')) return;
  }
  stopComposeAutosave();
  state.composeDirty = false;
  state.composeMinimized = false;
  state.composeDraftSource = null;
  $('#composeModal').classList.add('is-hidden');
  $('#composeDock').classList.add('is-hidden');
}

/* ---------------- 移动端：抽屉与底部标签栏 ---------------- */

function openDrawer() {
  document.body.classList.add('drawer-open');
  $('#drawerMask').classList.remove('is-hidden');
}

function closeDrawer() {
  document.body.classList.remove('drawer-open');
  $('#drawerMask').classList.add('is-hidden');
}

function setActiveTab(name) {
  document.querySelectorAll('.mtab').forEach((t) =>
    t.classList.toggle('is-active', t.dataset.tab === name));
}

// syncActiveTab 按当前视图状态同步标签高亮。
function syncActiveTab() {
  if (!$('#settingsModal').classList.contains('is-hidden')) { setActiveTab('settings'); return; }
  setActiveTab(state.mode === 'contacts' ? 'contacts' : 'mail');
}

// enableComposeDrag 让写信悬浮窗可通过标题栏拖动；窗口边缘由 CSS resize 调整大小。
function enableComposeDrag() {
  const header = document.querySelector('#composeModal .compose-header');
  const win = document.querySelector('#composeModal .compose-window');
  header.addEventListener('pointerdown', (e) => {
    if (e.target.closest('button')) return;
    const rect = win.getBoundingClientRect();
    // 从右下锚点切换为 left/top，拖动时尺寸不跟着变
    win.style.right = 'auto';
    win.style.bottom = 'auto';
    win.style.left = rect.left + 'px';
    win.style.top = rect.top + 'px';
    const offX = e.clientX - rect.left;
    const offY = e.clientY - rect.top;
    header.classList.add('is-dragging');
    try { header.setPointerCapture(e.pointerId); } catch (_) { /* 合成事件等场景忽略 */ }
    const onMove = (ev) => {
      const x = Math.min(Math.max(ev.clientX - offX, -rect.width + 90), window.innerWidth - 90);
      const y = Math.min(Math.max(ev.clientY - offY, 0), window.innerHeight - 48);
      win.style.left = x + 'px';
      win.style.top = y + 'px';
    };
    const onUp = () => {
      header.classList.remove('is-dragging');
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
  });
}

function renderComposeAtts() {
  const box = $('#composeAtts');
  box.innerHTML = '';
  if (!state.composeFiles.length) {
    box.classList.add('is-hidden');
    return;
  }
  box.classList.remove('is-hidden');
  state.composeFiles.forEach((f, i) => {
    const row = el('div', 'c-att');
    row.innerHTML =
      `<span class="att-ic">${ICON.folder}</span>
       <span class="c-att-name">${esc(f.name)}</span>
       <span class="c-att-size">${fmtSize(f.size)}</span>
       <button data-rm="${i}" title="移除">
         <svg viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"><path d="M18 6 6 18M6 6l12 12"/></svg>
       </button>`;
    box.appendChild(row);
  });
}

// composeText 从编辑器 HTML 提取纯文本
function composeText(html) {
  if (!html) return '';
  const doc = new DOMParser().parseFromString(html, 'text/html');
  // 块级元素之间补换行，保留表格/段落/列表的可读性
  doc.body.querySelectorAll('p,div,br,tr,li,h1,h2,h3,h4,h5,h6,blockquote').forEach((n) => n.append('\n'));
  return (doc.body.textContent || '').replace(/\n{3,}/g, '\n\n').trim();
}

// appendMissingStyles 把 defaults 中尚未出现在 el 内联 style 的声明补全到末尾，不覆盖已有样式。
function appendMissingStyles(el, defaults) {
  const raw = (el.getAttribute('style') || '').replace(/windowtext/gi, '#000000');
  const present = new Set();
  raw.split(';').forEach((d) => {
    const i = d.indexOf(':');
    if (i > 0) present.add(d.slice(0, i).trim().toLowerCase());
  });
  const add = [];
  for (const [prop, val, checkRe] of defaults) {
    if (present.has(prop)) continue;
    if (checkRe && checkRe.test(raw)) continue;
    add.push(prop + ':' + val);
  }
  if (add.length || raw !== (el.getAttribute('style') || '')) {
    const next = add.length
      ? (raw ? raw.replace(/;?\s*$/, ';') + add.join(';') : add.join(';'))
      : raw;
    if (next) el.setAttribute('style', next);
  }
}

// normalizeComposeHTML 将编辑器 HTML 归一化为与写信预览完全一致的内联样式邮件 HTML：
// 1. 修复粘贴 Office 表格丢失的边框宽度/样式并拆掉 <figure class="table"> 外壳（继承尺寸/对齐）；
// 2. 为无内联样式的段落、列表、表格、标题、引用、代码块、分割线、链接与签名补齐与编辑区相同的内联样式，
//    保证收件方看到的排版与文本框预览一致，同时不覆盖外部粘贴带入的自定义格式。
function normalizeComposeHTML(html) {
  if (!html) return '';
  const doc = new DOMParser().parseFromString(html, 'text/html');

  // 1) 拆掉 CKEditor <figure class="table"> 外壳，继承其 style 与对齐类到 <table>
  const contentTables = new Set();
  doc.querySelectorAll('figure.table').forEach((fig) => {
    const tbl = fig.querySelector('table');
    if (!tbl) { fig.remove(); return; }
    const isLayout = fig.classList.contains('layout-table') || tbl.classList.contains('layout-table');
    if (!isLayout) contentTables.add(tbl);
    const figStyle = fig.getAttribute('style') || '';
    if (figStyle) {
      const decls = [];
      figStyle.split(';').forEach((d) => {
        const i = d.indexOf(':');
        if (i > 0) decls.push([d.slice(0, i).trim().toLowerCase(), d.slice(i + 1).trim()]);
      });
      appendMissingStyles(tbl, decls);
    }
    if (fig.classList.contains('table-style-align-center')) {
      appendMissingStyles(tbl, [['margin-left', 'auto', /\bmargin\b/i], ['margin-right', 'auto', /\bmargin\b/i]]);
    } else if (fig.classList.contains('table-style-block-align-right')) {
      appendMissingStyles(tbl, [['margin-left', 'auto', /\bmargin\b/i], ['margin-right', '0', /\bmargin\b/i]]);
    } else if (fig.classList.contains('table-style-align-left')) {
      appendMissingStyles(tbl, [['float', 'left'], ['margin-right', '16px', /\bmargin\b/i]]);
    } else if (fig.classList.contains('table-style-align-right')) {
      appendMissingStyles(tbl, [['float', 'right'], ['margin-left', '16px', /\bmargin\b/i]]);
    }
    const cap = fig.querySelector(':scope > figcaption');
    if (cap && !tbl.querySelector(':scope > caption')) {
      const c = doc.createElement('caption');
      c.innerHTML = cap.innerHTML;
      c.setAttribute('style', 'caption-side:top;padding:6px;font-size:0.85em;text-align:center;');
      tbl.prepend(c);
    }
    fig.replaceWith(tbl);
  });

  // 2) 表格与单元格修复 + 默认边框/内边距/表头对齐补齐
  const STYLE_KW = new Set(['none', 'hidden', 'dotted', 'dashed', 'solid', 'double', 'groove', 'ridge', 'inset', 'outset']);
  const isLen = (t) => t === '0' || /^-?\d+(\.\d+)?(px|pt|em|rem|%|ex|ch|vw|vh|cm|mm|in|pc)$/i.test(t);
  const expand4 = (v) => {
    const p = v.trim().split(/\s+/);
    if (p.length === 1) return [p[0], p[0], p[0], p[0]];
    if (p.length === 2) return [p[0], p[1], p[0], p[1]];
    if (p.length === 3) return [p[0], p[1], p[2], p[1]];
    return [p[0], p[1], p[2], p[3]];
  };

  doc.querySelectorAll('table').forEach((tbl) => {
    const isLayout = tbl.classList.contains('layout-table') ||
      tbl.getAttribute('border') === '0' || tbl.getAttribute('role') === 'presentation';
    if (!isLayout && (tbl.classList.contains('table') || contentTables.has(tbl))) {
      contentTables.add(tbl);
    }
    const tDefaults = [
      ['border-collapse', 'collapse'],
      ['border-spacing', '0'],
    ];
    if (contentTables.has(tbl)) {
      tDefaults.push(['margin', '8px 0', /\bmargin(?:-(?:top|right|bottom|left))?\s*:/i]);
    }
    appendMissingStyles(tbl, tDefaults);

    const isContentTbl = contentTables.has(tbl) && !isLayout;
    const noCellPad = tbl.getAttribute('cellpadding') === '0';
    tbl.querySelectorAll('td, th').forEach((el) => {
      let style = (el.getAttribute('style') || '').replace(/windowtext/gi, '#000000');
      if (/border/i.test(style)) {
        const decls = [];
        style.split(';').forEach((d) => {
          const i = d.indexOf(':');
          if (i > 0) decls.push([d.slice(0, i).trim().toLowerCase(), d.slice(i + 1).trim()]);
        });
        const get = (name) => {
          for (let k = decls.length - 1; k >= 0; k--) if (decls[k][0] === name) return decls[k][1];
          return '';
        };
        const edgeStyle = ['', '', '', ''];
        const edgeWidth = ['', '', '', ''];
        const edgeColor = ['', '', '', ''];
        const names = ['top', 'right', 'bottom', 'left'];
        names.forEach((n, idx) => {
          let s = get('border-' + n + '-style');
          let w = get('border-' + n + '-width');
          let c = get('border-' + n + '-color');
          if (!s && get('border-style')) s = expand4(get('border-style'))[idx];
          if (!w && get('border-width')) w = expand4(get('border-width'))[idx];
          if (!c && get('border-color')) c = expand4(get('border-color'))[idx];
          const bs = get('border');
          if (bs && (!s || !w || !c)) {
            bs.split(/\s+/).forEach((t) => {
              if (!t) return;
              if (STYLE_KW.has(t.toLowerCase())) { if (!s) s = t; }
              else if (isLen(t)) { if (!w) w = t; }
              else if (!c) c = t;
            });
          }
          edgeStyle[idx] = s; edgeWidth[idx] = w; edgeColor[idx] = c;
        });
        const add = [];
        names.forEach((n, idx) => {
          const s = edgeStyle[idx], w = edgeWidth[idx], c = edgeColor[idx];
          const shown = s && s.toLowerCase() !== 'none' && s.toLowerCase() !== 'hidden';
          if (shown && !w) add.push('border-' + n + '-width:0.5pt');
          if (!s && c) {
            add.push('border-' + n + '-style:solid');
            if (!w) add.push('border-' + n + '-width:0.5pt');
          }
        });
        if (add.length) style = (style ? style.replace(/;?\s*$/, ';') : '') + add.join(';');
      }
      if (style) el.setAttribute('style', style);

      if (isContentTbl) {
        const cDefaults = [];
        if (!/\bborder\b/i.test(style)) cDefaults.push(['border', '1px solid #bfbfbf', /\bborder/i]);
        if (!noCellPad) cDefaults.push(['padding', '6px 8px', /\bpadding/i]);
        if (el.tagName.toLowerCase() === 'th') {
          const tr = el.parentElement;
          const trHasBg = tr && /\bbackground/i.test(tr.getAttribute('style') || '');
          if (!trHasBg) cDefaults.push(['background-color', '#f2f2f2', /\bbackground/i]);
          cDefaults.push(['font-weight', '700'], ['text-align', 'left']);
        }
        appendMissingStyles(el, cDefaults);
      }
    });
  });

  // 3) 段落、列表、标题、引用、代码块、分割线、链接与签名（仅补齐未显式指定的值）
  doc.querySelectorAll('p').forEach((p) => {
    appendMissingStyles(p, [['margin', '0', /\bmargin(?:-(?:top|bottom))?\s*:/i]]);
  });
  doc.querySelectorAll('ul, ol').forEach((list) => {
    appendMissingStyles(list, [
      ['padding-left', '24px', /\bpadding\s*:/i],
      ['margin', '6px 0', /\bmargin(?:-(?:top|bottom))?\s*:/i],
    ]);
  });
  const headingSpec = {
    h1: ['1.6em', '0.6em 0 0.35em', '1.35'],
    h2: ['1.35em', '0.6em 0 0.35em', '1.35'],
    h3: ['1.15em', '0.55em 0 0.3em', '1.4'],
    h4: ['1em', '0.5em 0 0.25em', '1.4'],
    h5: ['1em', '0.5em 0 0.25em', '1.4'],
    h6: ['1em', '0.5em 0 0.25em', '1.4'],
  };
  doc.querySelectorAll('h1, h2, h3, h4, h5, h6').forEach((h) => {
    const spec = headingSpec[h.tagName.toLowerCase()];
    appendMissingStyles(h, [
      ['font-size', spec[0]],
      ['margin', spec[1], /\bmargin(?:-(?:top|bottom))?\s*:/i],
      ['line-height', spec[2]],
    ]);
  });
  doc.querySelectorAll('blockquote').forEach((bq) => {
    appendMissingStyles(bq, [
      ['border-left', '3px solid #d7dee4', /\bborder(?:-left)?\s*:/i],
      ['padding-left', '12px', /\bpadding\s*:/i],
      ['margin', '8px 0', /\bmargin(?:-(?:top|bottom|left|right))?\s*:/i],
      ['color', '#62748a'],
    ]);
  });
  doc.querySelectorAll('pre').forEach((pre) => {
    appendMissingStyles(pre, [
      ['background-color', '#f4f5f6', /\bbackground/i],
      ['border', '1px solid #c4c4c4', /\bborder/i],
      ['border-radius', '2px'],
      ['padding', '12px 14px', /\bpadding/i],
      ['margin', '10px 0', /\bmargin(?:-(?:top|bottom))?\s*:/i],
      ['white-space', 'pre-wrap'],
      ['font-family', 'Consolas, "Courier New", monospace'],
      ['font-size', '13.5px'],
      ['line-height', '1.55'],
      ['color', '#353535'],
    ]);
  });
  doc.querySelectorAll('code').forEach((code) => {
    if (code.closest('pre')) return;
    appendMissingStyles(code, [
      ['background-color', '#f4f5f6', /\bbackground/i],
      ['border-radius', '2px'],
      ['padding', '1px 4px', /\bpadding/i],
      ['font-family', 'Consolas, "Courier New", monospace'],
      ['font-size', '0.92em'],
    ]);
  });
  doc.querySelectorAll('hr').forEach((hr) => {
    appendMissingStyles(hr, [
      ['border', '0', /\bborder/i],
      ['border-top', '1px solid #d7dee4', /\bborder(?:-top)?\s*:/i],
      ['height', '0'],
      ['margin', '14px 0', /\bmargin(?:-(?:top|bottom))?\s*:/i],
    ]);
  });
  doc.querySelectorAll('a').forEach((a) => {
    appendMissingStyles(a, [['color', '#0078d4']]);
  });
  doc.querySelectorAll('.c-signature').forEach((sig) => {
    appendMissingStyles(sig, [
      ['margin-top', '14px', /\bmargin\b/i],
      ['padding-top', '10px', /\bpadding\b/i],
      ['border-top', '1px solid #e8edf0', /\bborder\b/i],
      ['color', '#62748a'],
      ['font-size', '13.5px'],
      ['line-height', '1.6'],
    ]);
  });

  return doc.body.innerHTML;
}

function collectMeta() {
  [rfTo, rfCc, rfBcc].forEach((f) => f.commitRaw());
  const html = ckEditor ? normalizeComposeHTML(ckEditor.getData()) : '';
  return {
    to: rfTo.values(),
    cc: rfCc.values(),
    bcc: rfBcc.values(),
    subject: $('#cSubject').value,
    text: composeText(html),
    html,
  };
}

async function submitSend() {
  const meta = collectMeta();
  if (!meta.to.length) {
    toast('请填写收件人', 'error');
    rfTo.focus();
    return;
  }
  // 回复时带上邮件线索
  const k = parseOpenKey();
  if (k && (state.composeMode === 'reply' || state.composeMode === 'replyAll')) {
    const orig = state.messages.find(
      (x) => x.accountId === k.acc && x.mailbox === k.mb && x.uid === k.uid);
    if (orig && orig.messageId) {
      meta.inReplyTo = orig.messageId;
      meta.references = [orig.messageId];
    }
  }
  if (state.composeDraftSource && state.composeDraftSource.accountId === state.composeAccount.id) {
    meta.replaceMailbox = state.composeDraftSource.mailbox;
    meta.replaceUid = state.composeDraftSource.uid;
  }

  const fd = new FormData();
  fd.append('meta', JSON.stringify(meta));
  for (const f of state.composeFiles) fd.append('attachment', f, f.name);
  const accId = state.composeAccount.id;

  // 若已有待发送任务，立即发掉上一个
  if (state.pendingUndoSend) {
    clearTimeout(state.pendingUndoSend.timer);
    clearInterval(state.pendingUndoSend.tick);
    state.pendingUndoSend.exec();
    state.pendingUndoSend = null;
  }

  // 隐藏写信窗口，但先不清空内容以便用户 5 秒内撤销
  stopComposeAutosave();
  $('#composeModal').classList.add('is-hidden');
  $('#composeDock').classList.add('is-hidden');

  const execSend = async () => {
    $('#undoBar').classList.add('is-hidden');
    state.pendingUndoSend = null;
    try {
      await request('POST', '/api/accounts/' + accId + '/send', fd);
      state.composeDirty = false;
      state.composeDraftSource = null;
      toast('邮件发送成功', 'success');
      setTimeout(() => loadView(true), 1200);
    } catch (e) {
      toast('发送失败：' + e.message, 'error', 6000);
      // 发送失败时恢复写信窗口方便重试
      $('#composeModal').classList.remove('is-hidden');
      startComposeAutosave();
    }
  };

  let sec = 5;
  $('#undoText').textContent = `邮件将在 ${sec} 秒后发送…`;
  $('#undoBar').classList.remove('is-hidden');
  const tick = setInterval(() => {
    sec--;
    if (sec > 0) $('#undoText').textContent = `邮件将在 ${sec} 秒后发送…`;
  }, 1000);
  const timer = setTimeout(() => {
    clearInterval(tick);
    execSend();
  }, 5000);

  state.pendingUndoSend = { timer, tick, exec: execSend };
}

function cancelUndoSend() {
  if (!state.pendingUndoSend) return;
  clearTimeout(state.pendingUndoSend.timer);
  clearInterval(state.pendingUndoSend.tick);
  state.pendingUndoSend = null;
  $('#undoBar').classList.add('is-hidden');
  $('#composeModal').classList.remove('is-hidden');
  startComposeAutosave();
  toast('已撤销发送，可继续编辑');
}

async function submitDraft(silent) {
  const meta = collectMeta();
  if (!meta.to.length && !meta.subject && !meta.text.trim()) {
    if (!silent) toast('草稿内容为空', 'error');
    return;
  }
  if (state.composeDraftSource && state.composeDraftSource.accountId === state.composeAccount.id) {
    meta.replaceMailbox = state.composeDraftSource.mailbox;
    meta.replaceUid = state.composeDraftSource.uid;
  }
  const fd = new FormData();
  fd.append('meta', JSON.stringify(meta));
  for (const f of state.composeFiles) fd.append('attachment', f, f.name);

  try {
    await request('POST', '/api/accounts/' + state.composeAccount.id + '/draft', fd);
    state.composeDirty = false;
    state.composeDraftSource = null;
    if (silent) {
      const now = new Date();
      const hh = String(now.getHours()).padStart(2, '0');
      const mm = String(now.getMinutes()).padStart(2, '0');
      $('#composeAutoStatus').textContent = `已自动保存于 ${hh}:${mm}`;
    } else {
      closeCompose(true);
      toast('已保存到草稿箱', 'success');
    }
  } catch (e) {
    if (!silent) toast('保存失败：' + e.message, 'error');
  }
}

/* =====================================================================
   设置（账号管理）
   ===================================================================== */

function openSettings() {
  renderSettings();
  $('#settingsModal').classList.remove('is-hidden');
  syncActiveTab();
}

function renderSettings() {
  // 重建设置面板前，停掉旧的首收进度轮询
  stopSyncProgressTimer();
  $('#settingsTitle').textContent =
    '账号管理' + (state.user ? ' · ' + state.user.displayName : '');
  const body = $('#settingsBody');
  body.innerHTML = '';

  // 左侧导航选中项：账号 id 或 'general'（通用设置）。默认当前账号。
  if (state.settingsSel === undefined) {
    state.settingsSel = state.current ? state.current.id : 'general';
  }
  const selValid = state.settingsSel === 'general' || state.settingsSel === 'push' ||
    state.settingsSel === 'rules' || state.accounts.some((a) => a.id === state.settingsSel);
  if (!selValid) {
    state.settingsSel = state.accounts.length ? state.accounts[0].id : 'general';
  }

  const layout = el('div', 's-layout');

  /* 左侧导航 */
  const nav = el('div', 's-nav');
  for (const a of state.accounts) {
    const item = el('button', 's-nav-item' + (a.id === state.settingsSel ? ' is-active' : ''));
    item.type = 'button';
    item.innerHTML =
      accAvatarHTML(a, 'av-sm') +
      `<span class="s-nav-meta">
         <span class="s-nav-name">${esc(a.remark || a.email)}</span>
         ${a.remark ? `<span class="s-nav-mail">${esc(a.email)}</span>` : ''}
       </span>`;
    item.addEventListener('click', () => { state.settingsSel = a.id; renderSettings(); });
    nav.appendChild(item);
  }
  const pushNav = el('button', 's-nav-item' + (state.settingsSel === 'push' ? ' is-active' : ''));
  pushNav.type = 'button';
  pushNav.innerHTML =
    '<span class="s-nav-ico" aria-hidden="true">' +
      '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
        '<path d="M18 8A6 6 0 0 0 6 8c0 7-3 9-3 9h18s-3-2-3-9"/>' +
        '<path d="M13.73 21a2 2 0 0 1-3.46 0"/>' +
      '</svg>' +
    '</span>' +
    '<span class="s-nav-meta"><span class="s-nav-name">手机提醒</span>' +
    '<span class="s-nav-mail">微信新邮件推送</span></span>';
  pushNav.addEventListener('click', () => { state.settingsSel = 'push'; renderSettings(); });
  nav.appendChild(pushNav);

  const rulesNav = el('button', 's-nav-item' + (state.settingsSel === 'rules' ? ' is-active' : ''));
  rulesNav.type = 'button';
  rulesNav.innerHTML =
    '<span class="s-nav-ico" aria-hidden="true">' +
      '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
        '<polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/>' +
      '</svg>' +
    '</span>' +
    '<span class="s-nav-meta"><span class="s-nav-name">收信规则</span>' +
    '<span class="s-nav-mail">自动分类与过滤</span></span>';
  rulesNav.addEventListener('click', () => { state.settingsSel = 'rules'; renderSettings(); });
  nav.appendChild(rulesNav);

  const gen = el('button', 's-nav-item' + (state.settingsSel === 'general' ? ' is-active' : ''));
  gen.type = 'button';
  gen.innerHTML =
    '<span class="s-nav-ico" aria-hidden="true">' +
      '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
        '<circle cx="12" cy="12" r="3"/>' +
        '<path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l-.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z"/>' +
      '</svg>' +
    '</span>' +
    '<span class="s-nav-meta"><span class="s-nav-name">通用</span>' +
    '<span class="s-nav-mail">外观、安全与存储</span></span>';
  gen.addEventListener('click', () => { state.settingsSel = 'general'; renderSettings(); });
  nav.appendChild(gen);
  layout.appendChild(nav);

  /* 右侧内容 */
  const panel = el('div', 's-panel');
  if (state.settingsSel === 'general') {
    renderGeneralSettings(panel);
  } else if (state.settingsSel === 'push') {
    renderPushSettings(panel);
  } else if (state.settingsSel === 'rules') {
    renderRulesSettings(panel);
  } else {
    const a = state.accounts.find((x) => x.id === state.settingsSel);
    if (a) {
      renderAccountSettings(panel, a);
      startSyncProgressTimer(a);
    }
  }
  layout.appendChild(panel);

  body.appendChild(layout);
}

function renderAccountSettings(panel, a) {
  const row = el('div', 's-account');
  row.innerHTML =
    '<div class="s-account-head">' +
    accAvatarHTML(a, 'av-sm') +
    `<div class="s-account-meta">
       <div class="s-account-name">${esc(a.remark || a.email)}</div>
       ${a.remark ? `<div class="s-account-mail">${esc(a.email)}</div>` : ''}
       <div class="s-account-host">${esc(a.imapHost + ':' + a.imapPort)} · ${esc(a.smtpHost + ':' + a.smtpPort)}</div>
     </div>
     <button class="s-remove" data-remove-id="${a.id}">删除账号</button>
     </div>
     <div class="s-syncprog is-hidden" id="syncProg-${a.id}">
       <div class="s-syncprog-head">
         <span class="s-syncprog-label">正在收取历史邮件…</span>
         <span class="s-syncprog-pct" id="syncProgPct-${a.id}">0%</span>
       </div>
       <div class="s-syncprog-track"><div class="s-syncprog-fill" id="syncProgFill-${a.id}"></div></div>
       <div class="s-syncprog-detail" id="syncProgDetail-${a.id}"></div>
       <div class="s-syncprog-err" id="syncProgErr-${a.id}"></div>
     </div>
     <div class="s-range">
       <label class="s-sig-label" for="rangeSel-${a.id}">收取历史邮件（扩大范围时后台补收，已收取的不会重复拉取）</label>
       <div class="s-range-row">
         <select id="rangeSel-${a.id}" class="s-sig-input s-range-sel">
           <option value="1w">最近一周</option>
           <option value="1m">最近一个月</option>
           <option value="3m">最近三个月</option>
           <option value="all">全部邮件</option>
         </select>
         <button type="button" class="mini-btn" data-range-sync="${a.id}">立即收取</button>
       </div>
       <div class="s-range-hint" id="rangeHint-${a.id}"></div>
     </div>
     <div class="s-naming">
       <label class="s-sig-label" for="remarkInput-${a.id}">邮箱备注名（仅本机显示，左侧列表与设置优先显示备注名）</label>
       <input type="text" id="remarkInput-${a.id}" class="s-sig-input" maxlength="100" placeholder="如：工作邮箱" value="${esc(a.remark || '')}">
       <label class="s-sig-label" for="dnInput-${a.id}">发件人昵称（发邮件时收件人看到的发件人名称）</label>
       <input type="text" id="dnInput-${a.id}" class="s-sig-input" maxlength="100" placeholder="如：张三" value="${esc(a.displayName || '')}">
       <div class="s-sig-actions"><button type="button" class="mini-btn" data-naming-save="${a.id}">保存名称</button></div>
     </div>
     <div class="s-naming">
       <span class="s-sig-label">主题色（左侧头像与列表徽标的颜色，点击即保存生效）</span>
       <div class="color-pick" data-color-pick="${a.id}">${colorPickerHTML(a.color ?? -1, a.id, a.remark || a.email)}</div>
     </div>
     <div class="s-sig">
       <label class="s-sig-label">邮件签名（支持加粗、链接等富文本格式，写信/回复/转发时自动插入）</label>
       <div class="s-sig-toolbar" data-sig-tb="${a.id}">
         <button type="button" data-cmd="bold"><b>B</b></button>
         <button type="button" data-cmd="italic"><i>I</i></button>
         <button type="button" data-cmd="underline"><u>U</u></button>
         <button type="button" data-cmd="link">链接</button>
         <button type="button" data-cmd="clear">清除格式</button>
       </div>
       <div id="sigInput-${a.id}" class="s-sig-rich" contenteditable="true"></div>
       <div class="s-sig-actions"><button type="button" class="mini-btn" data-sig-save="${a.id}">保存签名</button></div>
     </div>
     ${a.authMethod !== 'oauth2' ? `
     <div class="s-naming">
       <span class="s-sig-label">连接与凭证（修改密码/授权码或服务器参数，无需删号重加）</span>
       <input type="password" id="cfgPwd-${a.id}" class="s-sig-input" placeholder="新密码 / 客户端授权码（留空则不修改）" autocomplete="new-password">
       <input type="text" id="cfgUser-${a.id}" class="s-sig-input" placeholder="登录用户名（默认与邮箱一致）" value="${esc(a.username || '')}">
       <div class="s-config-grid">
         <input type="text" id="cfgImapHost-${a.id}" class="s-sig-input" placeholder="IMAP 主机" value="${esc(a.imapHost || '')}">
         <input type="number" id="cfgImapPort-${a.id}" class="s-sig-input" placeholder="993" value="${a.imapPort || 993}">
         <select id="cfgImapSec-${a.id}" class="s-sig-input">
           <option value="ssl" ${a.imapSecurity === 'ssl' ? 'selected' : ''}>SSL/TLS</option>
           <option value="starttls" ${a.imapSecurity === 'starttls' ? 'selected' : ''}>STARTTLS</option>
           <option value="none" ${a.imapSecurity === 'none' ? 'selected' : ''}>不加密</option>
         </select>
       </div>
       <div class="s-config-grid">
         <input type="text" id="cfgSmtpHost-${a.id}" class="s-sig-input" placeholder="SMTP 主机" value="${esc(a.smtpHost || '')}">
         <input type="number" id="cfgSmtpPort-${a.id}" class="s-sig-input" placeholder="465" value="${a.smtpPort || 465}">
         <select id="cfgSmtpSec-${a.id}" class="s-sig-input">
           <option value="ssl" ${a.smtpSecurity === 'ssl' ? 'selected' : ''}>SSL/TLS</option>
           <option value="starttls" ${a.smtpSecurity === 'starttls' ? 'selected' : ''}>STARTTLS</option>
           <option value="none" ${a.smtpSecurity === 'none' ? 'selected' : ''}>不加密</option>
         </select>
       </div>
       <div class="s-sig-actions"><button type="button" class="mini-btn" data-cfg-save="${a.id}">验证并保存连接配置</button></div>
     </div>` : ''}`;
  panel.appendChild(row);

  // 初始化富文本签名内容（兼容旧版纯文本签名）
  const sigEl = row.querySelector('#sigInput-' + a.id);
  if (sigEl) {
    const rawSig = (a.signature || '').trim();
    sigEl.innerHTML = /<[a-z][\s\S]*>/i.test(rawSig)
      ? rawSig
      : esc(rawSig).replace(/\r?\n/g, '<br>');
  }
  const tb = row.querySelector('[data-sig-tb="' + a.id + '"]');
  if (tb && sigEl) {
    tb.addEventListener('click', (e) => {
      const b = e.target.closest('[data-cmd]');
      if (!b) return;
      sigEl.focus();
      const cmd = b.dataset.cmd;
      if (cmd === 'link') {
        const u = window.prompt('请输入链接地址（如 https://example.com）：');
        if (u) document.execCommand('createLink', false, u);
      } else if (cmd === 'clear') {
        document.execCommand('removeFormat', false, null);
      } else {
        document.execCommand(cmd, false, null);
      }
    });
  }

  // 收取范围下拉默认选中账号当前设置，并显示已收取范围提示
  const sel = row.querySelector('#rangeSel-' + a.id);
  if (sel) sel.value = a.syncRange || '1m';
  updateRangeHint(a);
}

// 收取范围显示名
const RANGE_NAMES = { '1w': '最近一周', '1m': '最近一个月', '3m': '最近三个月', 'all': '全部邮件' };
function rangeName(r) { return RANGE_NAMES[r] || r || '未设置'; }

// 更新设置面板中的「已收取范围」提示
function updateRangeHint(a) {
  const hint = document.getElementById('rangeHint-' + a.id);
  if (!hint) return;
  const max = a.maxSyncedRange;
  hint.textContent = max
    ? '已收取范围：' + rangeName(max) + '；选择更大的范围并点击「立即收取」可后台补收'
    : '尚未收取过历史邮件，选择范围后点击「立即收取」开始收取';
}

/* 后台首收进度轮询：仅在设置界面的账号面板打开时运行，收取完成自动隐藏 */
function stopSyncProgressTimer() {
  state.syncProgToken = null;
  if (state.syncProgTimer) {
    clearInterval(state.syncProgTimer);
    state.syncProgTimer = null;
  }
}

function startSyncProgressTimer(a) {
  stopSyncProgressTimer();
  const token = {};
  state.syncProgToken = token;

  const tick = async () => {
    let p;
    try {
      p = await api.get('/api/accounts/' + a.id + '/sync-progress');
    } catch (_) { return; }
    // 面板已切换或设置已关闭：丢弃过期回调，避免误停新轮询
    if (state.syncProgToken !== token) return;
    const box = document.getElementById('syncProg-' + a.id);
    if (!box) { stopSyncProgressTimer(); return; }
    const pctEl = document.getElementById('syncProgPct-' + a.id);
    const fillEl = document.getElementById('syncProgFill-' + a.id);
    const detailEl = document.getElementById('syncProgDetail-' + a.id);
    const errEl = document.getElementById('syncProgErr-' + a.id);

    if (p && p.running) {
      token.wasRunning = true;
      box.classList.remove('is-hidden');
      errEl.textContent = '';
      const pct = Math.max(0, Math.min(100, p.percent || 0));
      pctEl.textContent = pct + '%';
      fillEl.style.width = pct + '%';
      const parts = [];
      if (p.total > 0) parts.push('已收 ' + p.done + ' / 共 ' + p.total + ' 封');
      if (p.foldersTotal > 0) parts.push('文件夹 ' + p.foldersDone + '/' + p.foldersTotal);
      detailEl.textContent = parts.join(' · ');
      return;
    }

    // 已不在运行
    if (token.wasRunning && p && p.error) {
      // 收取失败：保留进度条区域并展示错误
      box.classList.remove('is-hidden');
      errEl.textContent = '收取出错：' + p.error;
    } else {
      box.classList.add('is-hidden');
      if (token.wasRunning) {
        toast('历史邮件收取完成', 'success');
        loadAllFolders().catch(() => {});
        const modalHidden = $('#settingsModal').classList.contains('is-hidden');
        if (!modalHidden && state.current && state.current.id === a.id) {
          loadView(true).catch(() => {});
        }
      }
    }
    stopSyncProgressTimer();
  };

  tick();
  state.syncProgTimer = setInterval(tick, 2000);
}

function renderGeneralSettings(panel) {
  const sec = el('div', 's-section');
  sec.innerHTML =
    '<div class="s-section-title">外观与布局</div>' +
    '<div class="theme-row">' +
    '<button type="button" class="theme-opt" data-theme-set="light">' +
    '<span class="theme-preview theme-preview-light"></span><span>亮色</span></button>' +
    '<button type="button" class="theme-opt" data-theme-set="dark">' +
    '<span class="theme-preview theme-preview-dark"></span><span>暗色</span></button>' +
    '</div>' +
    '<div class="s-switch-row" style="margin-top:12px">' +
      '<div><div>紧凑邮件列表</div><div class="s-switch-desc">隐藏正文摘要，每屏显示更多邮件</div></div>' +
      `<input type="checkbox" id="optCompact" ${state.density === 'compact' ? 'checked' : ''} />` +
    '</div>';
  panel.appendChild(sec);

  const secPref = el('div', 's-section');
  secPref.innerHTML =
    '<div class="s-section-title">隐私与浏览器提醒</div>' +
    '<div class="s-switch-row">' +
      '<div><div>默认拦截外部图片</div><div class="s-switch-desc">防止发件人通过远程图片追踪阅读记录，可在邮件顶部按需加载</div></div>' +
      `<input type="checkbox" id="optBlockImg" ${state.blockExtImg ? 'checked' : ''} />` +
    '</div>' +
    '<div class="s-switch-row">' +
      '<div><div>浏览器桌面通知</div><div class="s-switch-desc">无需托盘客户端，收到新邮件时弹出系统桌面通知（支持 macOS / Linux / Windows）</div></div>' +
      `<input type="checkbox" id="optWebNotify" ${state.webNotify ? 'checked' : ''} />` +
    '</div>' +
    '<div class="s-switch-row">' +
      '<div><div>新邮件提示音</div><div class="s-switch-desc">收到新邮件时播放轻柔提示音</div></div>' +
      `<input type="checkbox" id="optWebSound" ${state.webSound ? 'checked' : ''} />` +
    '</div>';
  panel.appendChild(secPref);

  const secSec = el('div', 's-section');
  secSec.innerHTML =
    '<div class="s-section-title">账号与部署安全</div>' +
    '<div class="s-switch-row">' +
      '<div><div>关闭新用户开放注册</div><div class="s-switch-desc">公网自部署建议开启，防止陌生人注册账号</div></div>' +
      '<input type="checkbox" id="optRegDisabled" />' +
    '</div>' +
    '<div style="margin-top:12px;display:flex;flex-direction:column;gap:8px">' +
      '<div class="s-sig-label" style="margin:0">修改 Varmail 登录密码</div>' +
      '<input type="password" id="pwdOld" class="s-sig-input" placeholder="当前密码" autocomplete="current-password" />' +
      '<input type="password" id="pwdNew" class="s-sig-input" placeholder="新密码（至少 6 位）" autocomplete="new-password" />' +
      '<input type="password" id="pwdNew2" class="s-sig-input" placeholder="再次输入新密码" autocomplete="new-password" />' +
      '<div class="s-sig-actions"><button type="button" class="mini-btn" id="btnChangePwd">修改登录密码</button></div>' +
    '</div>';
  panel.appendChild(secSec);

  const sec2 = el('div', 's-section');
  sec2.innerHTML =
    '<div class="s-section-title">数据与存储</div>' +
    '<div class="s-datadir-current">当前数据目录：<span id="dataDirNow">读取中…</span></div>' +
    '<input type="text" id="newDataDir" class="s-datadir-input" placeholder="新目录完整路径，如 D:\\VarmailData">' +
    '<label class="s-datadir-migrate"><input type="checkbox" id="migrateData" checked> ' +
    '同时迁移现有邮件、账号密码和主密钥（推荐）</label>' +
    '<div class="s-datadir-actions"><button type="button" class="mini-btn" id="applyDataDir">保存并重启</button></div>' +
    '<div class="s-datadir-hint">也可通过命令行参数 -data-dir 或环境变量 VARMAIL_DATA_DIR 指定</div>';
  panel.appendChild(sec2);
  loadDataDirInfo();

  // 外观：高亮当前主题
  const cur = document.documentElement.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
  sec.querySelectorAll('[data-theme-set]').forEach((b) => {
    if (b.dataset.themeSet === cur) b.classList.add('is-active');
    b.addEventListener('click', () => {
      setTheme(b.dataset.themeSet);
      sec.querySelectorAll('[data-theme-set]').forEach((x) =>
        x.classList.toggle('is-active', x.dataset.themeSet === b.dataset.themeSet));
    });
  });

  // 紧凑模式
  sec.querySelector('#optCompact').addEventListener('change', (e) => {
    state.density = e.target.checked ? 'compact' : 'normal';
    document.body.classList.toggle('density-compact', e.target.checked);
    try { localStorage.setItem('varmail_density', state.density); } catch (_) {}
  });

  // 隐私与浏览器提醒
  secPref.querySelector('#optBlockImg').addEventListener('change', (e) => {
    state.blockExtImg = e.target.checked;
    try { localStorage.setItem('varmail_block_ext_img', e.target.checked ? '1' : '0'); } catch (_) {}
    toast(e.target.checked ? '已开启默认拦截外部图片' : '已关闭默认拦截外部图片', 'success');
  });
  secPref.querySelector('#optWebNotify').addEventListener('change', async (e) => {
    if (e.target.checked && typeof Notification !== 'undefined' && Notification.permission === 'default') {
      const p = await Notification.requestPermission();
      if (p !== 'granted') {
        e.target.checked = false;
        toast('浏览器未授予通知权限', 'error');
        return;
      }
    }
    state.webNotify = e.target.checked;
    try { localStorage.setItem('varmail_web_notify', e.target.checked ? '1' : '0'); } catch (_) {}
    toast(e.target.checked ? '已开启浏览器桌面通知' : '已关闭浏览器桌面通知', 'success');
  });
  secPref.querySelector('#optWebSound').addEventListener('change', (e) => {
    state.webSound = e.target.checked;
    try { localStorage.setItem('varmail_web_sound', e.target.checked ? '1' : '0'); } catch (_) {}
    if (e.target.checked) playNotifyBeep();
  });

  // 关闭注册开关
  const regBox = secSec.querySelector('#optRegDisabled');
  api.get('/api/system/settings').then((r) => {
    if (r) regBox.checked = !!r.registrationDisabled;
  }).catch(() => {});
  regBox.addEventListener('change', async () => {
    try {
      await api.put('/api/system/settings', { registrationDisabled: regBox.checked });
      toast(regBox.checked ? '已关闭新用户开放注册' : '已允许新用户注册', 'success');
    } catch (err) {
      regBox.checked = !regBox.checked;
      toast(err.message, 'error');
    }
  });

  // 修改登录密码
  secSec.querySelector('#btnChangePwd').addEventListener('click', async () => {
    const oldPassword = secSec.querySelector('#pwdOld').value;
    const newPassword = secSec.querySelector('#pwdNew').value;
    const newPassword2 = secSec.querySelector('#pwdNew2').value;
    if (!oldPassword || newPassword.length < 6) {
      toast('请填写当前密码，且新密码至少 6 位', 'error');
      return;
    }
    if (newPassword !== newPassword2) {
      toast('两次输入的新密码不一致', 'error');
      return;
    }
    try {
      await api.post('/api/auth/password', { oldPassword, newPassword });
      secSec.querySelector('#pwdOld').value = '';
      secSec.querySelector('#pwdNew').value = '';
      secSec.querySelector('#pwdNew2').value = '';
      toast('登录密码修改成功', 'success');
    } catch (err) {
      toast(err.message, 'error');
    }
  });
}

async function renderRulesSettings(panel) {
  const sec = el('div', 's-section');
  const accOpts = '<option value="0">全部邮箱</option>' +
    state.accounts.map((a) => `<option value="${a.id}">${esc(a.remark || a.email)}</option>`).join('');
  sec.innerHTML =
    '<div class="s-section-title">收信自动过滤规则</div>' +
    '<div class="s-datadir-hint" style="margin-bottom:10px">收件箱收到新邮件时，按以下规则自动标已读、加星标、移至垃圾箱、删除或移动到指定文件夹。</div>' +
    '<div class="s-rule-list" id="rulesList">加载中…</div>' +
    '<div class="s-rule-form">' +
      '<input type="text" id="rName" class="s-sig-input full" placeholder="规则名称（选填，如：账单归档）" />' +
      `<select id="rAcc" class="s-sig-input">${accOpts}</select>` +
      '<select id="rField" class="s-sig-input"><option value="from">发件人</option><option value="subject">主题</option><option value="to">收件人</option></select>' +
      '<select id="rOp" class="s-sig-input"><option value="contains">包含</option><option value="equals">完全等于</option></select>' +
      '<input type="text" id="rVal" class="s-sig-input" placeholder="匹配关键词或邮箱" />' +
      '<select id="rAct" class="s-sig-input"><option value="read">自动标为已读</option><option value="star">自动加星标</option><option value="junk">移至垃圾箱</option><option value="delete">自动删除</option><option value="move">移动到文件夹</option></select>' +
      '<input type="text" id="rDest" class="s-sig-input is-hidden" placeholder="目标文件夹名（如 Archive）" />' +
      '<button type="button" class="mini-btn full" id="rAddBtn">+ 添加规则</button>' +
    '</div>';
  panel.appendChild(sec);

  const actSel = sec.querySelector('#rAct');
  const destIn = sec.querySelector('#rDest');
  actSel.addEventListener('change', () => {
    destIn.classList.toggle('is-hidden', actSel.value !== 'move');
  });

  const FIELD_TXT = { from: '发件人', subject: '主题', to: '收件人' };
  const OP_TXT = { contains: '包含', equals: '等于' };
  const ACT_TXT = { read: '标为已读', star: '添加星标', junk: '移至垃圾箱', delete: '删除', move: '移动到' };

  const loadRules = async () => {
    const box = sec.querySelector('#rulesList');
    try {
      const list = await api.get('/api/rules');
      if (!list || !list.length) {
        box.innerHTML = '<div style="color:var(--muted);font-size:13px;padding:8px 0">暂无收信规则，可在下方添加。</div>';
        return;
      }
      box.innerHTML = list.map((r) => {
        const acc = r.accountId ? (state.accounts.find((a) => a.id === r.accountId)?.remark || state.accounts.find((a) => a.id === r.accountId)?.email || '指定邮箱') : '全部邮箱';
        const actDesc = r.action === 'move' ? `移动到「${esc(r.targetFolder)}」` : (ACT_TXT[r.action] || r.action);
        return `<div class="s-rule-item" data-rid="${r.id}">
          <input type="checkbox" class="rule-toggle" ${r.enabled ? 'checked' : ''} title="启用/停用" />
          <div class="s-rule-info">
            <div class="s-rule-name">${esc(r.name)}</div>
            <div class="s-rule-desc">[${esc(acc)}] ${FIELD_TXT[r.matchField] || r.matchField} ${OP_TXT[r.matchOp] || r.matchOp} “${esc(r.matchValue)}” → ${actDesc}</div>
          </div>
          <button type="button" class="s-remove rule-del" style="padding:4px 9px;font-size:12px">删除</button>
        </div>`;
      }).join('');
      box.querySelectorAll('.s-rule-item').forEach((row) => {
        const id = Number(row.dataset.rid);
        const rule = list.find((x) => x.id === id);
        row.querySelector('.rule-toggle').addEventListener('change', async (e) => {
          try {
            await api.put('/api/rules/' + id, { ...rule, enabled: e.target.checked });
            rule.enabled = e.target.checked;
            toast(e.target.checked ? '规则已启用' : '规则已停用', 'success');
          } catch (err) {
            e.target.checked = !e.target.checked;
            toast(err.message, 'error');
          }
        });
        row.querySelector('.rule-del').addEventListener('click', async () => {
          try {
            await api.del('/api/rules/' + id);
            loadRules();
            toast('规则已删除', 'success');
          } catch (err) {
            toast(err.message, 'error');
          }
        });
      });
    } catch (err) {
      box.innerHTML = `<div style="color:var(--danger)">加载失败：${esc(err.message)}</div>`;
    }
  };

  sec.querySelector('#rAddBtn').addEventListener('click', async () => {
    const body = {
      name: sec.querySelector('#rName').value.trim(),
      accountId: Number(sec.querySelector('#rAcc').value) || 0,
      enabled: true,
      matchField: sec.querySelector('#rField').value,
      matchOp: sec.querySelector('#rOp').value,
      matchValue: sec.querySelector('#rVal').value.trim(),
      action: actSel.value,
      targetFolder: destIn.value.trim(),
    };
    if (!body.matchValue) { toast('请填写匹配关键词', 'error'); return; }
    if (body.action === 'move' && !body.targetFolder) { toast('请填写目标文件夹名', 'error'); return; }
    try {
      await api.post('/api/rules', body);
      sec.querySelector('#rName').value = '';
      sec.querySelector('#rVal').value = '';
      destIn.value = '';
      loadRules();
      toast('规则已添加', 'success');
    } catch (err) {
      toast(err.message, 'error');
    }
  });

  loadRules();
}

/* 主题切换：写入 <html data-theme> 并持久化到 localStorage */
function setTheme(mode) {
  document.documentElement.setAttribute('data-theme', mode);
  try { localStorage.setItem('varmail-theme', mode); } catch (e) { /* 忽略 */ }
}

async function loadDataDirInfo() {
  try {
    const r = await api.get('/api/system/data-dir');
    const now = $('#dataDirNow');
    if (now) now.textContent = r.dir;
  } catch (_) { /* 忽略 */ }
}

async function applyDataDirFlow(btn) {
  const dir = $('#newDataDir').value.trim();
  if (!dir) { toast('请填写新的数据目录路径', 'error'); return; }
  const migrate = $('#migrateData').checked;
  let r;
  try {
    r = await api.post('/api/system/data-dir', { dir, migrate });
  } catch (e) { toast(e.message, 'error'); return; }
  if (r.same) { toast('该目录就是当前数据目录'); return; }
  btn.disabled = true;
  toast('设置已保存，程序即将重启…');
  try { await api.post('/api/system/restart'); } catch (_) {}
  // 等待旧进程退出、新进程接管后刷新页面
  setTimeout(() => location.reload(), 3000);
}

/* =====================================================================
   设置（手机微信提醒）
   ===================================================================== */

// 三个推送渠道的界面文案与获取入口
const PUSH_META = {
  pushplus: {
    name: 'PushPlus（推送加）',
    tokenLabel: 'PushPlus Token',
    tokenPh: '粘贴 pushplus.plus 个人页的 Token',
    link: 'https://www.pushplus.plus/',
    linkText: '打开 PushPlus 官网获取 Token（微信扫码登录 → 一对一推送）',
    needTarget: false,
  },
  serverchan: {
    name: 'Server酱',
    tokenLabel: 'SendKey',
    tokenPh: 'SCT 或 sctp 开头的 SendKey',
    link: 'https://sct.ftqq.com/',
    linkText: '打开 Server酱官网获取 SendKey（微信扫码登录 → SendKey 页）',
    needTarget: false,
  },
  wxpusher: {
    name: 'WxPusher',
    tokenLabel: 'AppToken',
    tokenPh: 'AT_ 开头的应用 AppToken',
    link: 'https://wxpusher.zjiebox.com/',
    linkText: '打开 WxPusher 后台：创建应用获取 AppToken，并在「功能 → 微信小程序/关注公众号」后获取 UID',
    needTarget: true,
  },
};

function renderPushSettings(panel) {
  const sec = el('div', 's-section s-push');
  sec.innerHTML =
    '<div class="s-section-title">手机微信提醒</div>' +
    '<div class="s-datadir-current">新邮件除了在 Windows 托盘弹提醒，还可以通过 PushPlus / Server酱 / WxPusher ' +
    '转发到你的微信。手机上<b>无需安装任何 App</b>，只需微信关注对应公众号即可接收。<br>' +
    '同一轮同步收到多封邮件时会合并为一条通知（约 30 秒聚合窗口）。</div>' +

    '<label class="s-push-check"><input type="checkbox" id="pushEnabled"> 启用手机微信提醒</label>' +

    '<label class="s-sig-label" for="pushChannel" style="margin-top:12px">推送渠道</label>' +
    '<select id="pushChannel" class="s-sig-input">' +
    '<option value="pushplus">PushPlus（推送加）</option>' +
    '<option value="serverchan">Server酱</option>' +
    '<option value="wxpusher">WxPusher</option>' +
    '</select>' +

    '<a class="s-push-link" id="pushLink" target="_blank" rel="noopener"></a>' +

    '<label class="s-sig-label" for="pushToken" id="pushTokenLabel">凭证</label>' +
    '<input type="password" id="pushToken" class="s-sig-input" autocomplete="off" placeholder="">' +
    '<div class="s-push-hint" id="pushTokenHint"></div>' +

    '<div id="pushTargetBox">' +
    '<label class="s-sig-label" for="pushTarget">接收人 UID（UID_ 开头，多个用逗号分隔）</label>' +
    '<input type="text" id="pushTarget" class="s-sig-input" placeholder="UID_xxxxxxxxxxxx" autocomplete="off">' +
    '</div>' +

    '<label class="s-push-check"><input type="checkbox" id="pushDetail"> 通知内容显示发件人与主题</label>' +
    '<div class="s-push-hint">关闭后通知只提示「收到一封新邮件」，不向第三方渠道暴露邮件发件人与主题。</div>' +

    '<div class="s-push-quiet">' +
    '<label class="s-sig-label">免打扰时段（可选）</label>' +
    '<input type="time" id="pushQStart" class="s-sig-input"> <span>至</span> <input type="time" id="pushQEnd" class="s-sig-input">' +
    '<div class="s-push-hint">该时段内收到的邮件不推送；开始时间晚于结束时间表示跨夜（如 22:00 至 08:00）。</div>' +
    '</div>' +

    '<div class="s-push-actions">' +
    '<button type="button" class="mini-btn" id="pushSave">保存</button>' +
    '<button type="button" class="mini-btn" id="pushTest">发送测试通知</button>' +
    '</div>';
  panel.appendChild(sec);

  // 渠道切换：更新凭证标签、链接与 UID 输入框显隐
  const chSel = sec.querySelector('#pushChannel');
  const refreshChannel = () => {
    const meta = PUSH_META[chSel.value] || PUSH_META.pushplus;
    sec.querySelector('#pushTokenLabel').textContent = meta.tokenLabel;
    sec.querySelector('#pushToken').placeholder = meta.tokenPh;
    const link = sec.querySelector('#pushLink');
    link.href = meta.link;
    link.textContent = meta.linkText;
    sec.querySelector('#pushTargetBox').style.display = meta.needTarget ? '' : 'none';
  };
  chSel.addEventListener('change', refreshChannel);
  refreshChannel();

  sec.querySelector('#pushSave').addEventListener('click', () => savePushFlow(sec));
  sec.querySelector('#pushTest').addEventListener('click', () => testPushFlow(sec));

  // 拉取已保存配置（token 不回显，只提示是否已设置）
  (async () => {
    let cfg;
    try {
      cfg = await api.get('/api/push/config');
    } catch (e) { return; }
    sec.querySelector('#pushEnabled').checked = !!cfg.enabled;
    chSel.value = PUSH_META[cfg.channel] ? cfg.channel : 'pushplus';
    refreshChannel();
    sec.querySelector('#pushTarget').value = cfg.target || '';
    sec.querySelector('#pushDetail').checked = cfg.showDetail !== false;
    sec.querySelector('#pushQStart').value = cfg.quietStart || '';
    sec.querySelector('#pushQEnd').value = cfg.quietEnd || '';
    sec.querySelector('#pushTokenHint').textContent =
      cfg.tokenSet ? '已保存凭证，留空保存则不修改；更换渠道后请重新填写。' : '';
  })();
}

function collectPushConfig(sec) {
  return {
    enabled: sec.querySelector('#pushEnabled').checked,
    channel: sec.querySelector('#pushChannel').value,
    token: sec.querySelector('#pushToken').value.trim(),
    target: sec.querySelector('#pushTarget').value.trim(),
    showDetail: sec.querySelector('#pushDetail').checked,
    quietStart: sec.querySelector('#pushQStart').value || '',
    quietEnd: sec.querySelector('#pushQEnd').value || '',
  };
}

async function savePushFlow(sec) {
  const btn = sec.querySelector('#pushSave');
  const body = collectPushConfig(sec);
  if (body.enabled && !body.token &&
      !sec.querySelector('#pushTokenHint').textContent.includes('已保存凭证')) {
    toast('请先填写推送凭证', 'error');
    return;
  }
  btn.disabled = true;
  btn.textContent = '保存中…';
  try {
    const r = await api.put('/api/push/config', body);
    sec.querySelector('#pushToken').value = '';
    sec.querySelector('#pushTokenHint').textContent =
      r.tokenSet ? '已保存凭证，留空保存则不修改；更换渠道后请重新填写。' : '';
    toast(body.enabled ? '手机提醒已开启' : '配置已保存（提醒未启用）', 'success');
  } catch (e) {
    toast(e.message, 'error');
  } finally {
    btn.disabled = false;
    btn.textContent = '保存';
  }
}

async function testPushFlow(sec) {
  const btn = sec.querySelector('#pushTest');
  const body = collectPushConfig(sec);
  btn.disabled = true;
  btn.textContent = '发送中…';
  try {
    const r = await api.post('/api/push/test', body);
    toast(r.message || '测试通知已发送，请查看微信', 'success');
  } catch (e) {
    toast(e.message, 'error');
  } finally {
    btn.disabled = false;
    btn.textContent = '发送测试通知';
  }
}

async function saveSignatureFlow(id, btn) {
  const input = $('#sigInput-' + id);
  const rawText = (input.innerText || '').trim();
  const signature = rawText ? input.innerHTML.trim() : '';
  try {
    const r = await api.post('/api/accounts/' + id + '/signature', { signature });
    const acc = state.accounts.find((a) => a.id === id);
    if (acc) acc.signature = r.signature;
    if (state.current && state.current.id === id) state.current.signature = r.signature;
    btn.textContent = '已保存';
    setTimeout(() => { btn.textContent = '保存签名'; }, 1500);
    toast('签名已保存', 'success');
  } catch (e) {
    toast(e.message, 'error');
  }
}

async function removeAccount(id, btn) {
  if (btn.dataset.confirm !== '1') {
    btn.dataset.confirm = '1';
    btn.textContent = '确认删除？';
    setTimeout(() => {
      btn.dataset.confirm = '';
      btn.textContent = '删除账号';
    }, 3000);
    return;
  }
  try {
    toast('正在删除账号，请稍候…', '', 0);
    // 删除只操作本地库，15 秒足够；超时给出明确提示，避免点了像没反应。
    await api.del('/api/accounts/' + id, 15000);
    state.accounts = state.accounts.filter((a) => a.id !== id);
    delete state.foldersMap[id];
    state.collapsedAccs.delete(id);
    if (state.settingsSel === id) {
      state.settingsSel = state.accounts.length ? state.accounts[0].id : 'general';
    }
    if (state.current.id === id) {
      $('#settingsModal').classList.add('is-hidden');
      stopSyncProgressTimer();
      if (!state.accounts.length) {
        state.current = null;
        showWelcome();
      } else {
        await enterApp(state.accounts[0].id);
      }
    } else {
      renderSettings();
    }
    toast('账号已删除', 'success');
  } catch (e) {
    btn.dataset.confirm = '';
    btn.textContent = '删除账号';
    toast(e.message, 'error', 6000);
  }
}

/* =====================================================================
   文件夹选择浮层
   ===================================================================== */

function closePopover() {
  if (state.popover) {
    state.popover.remove();
    state.popover = null;
  }
}

/* ---------------- 邮件列表自定义右键菜单 ---------------- */

let mailCtxMenu = null;
let mailCtxTargetEl = null;

function closeMailContextMenu() {
  if (mailCtxMenu) {
    mailCtxMenu.remove();
    mailCtxMenu = null;
  }
  if (mailCtxTargetEl) {
    mailCtxTargetEl.classList.remove('is-ctx-target');
    mailCtxTargetEl = null;
  }
}

async function mailContextAct(act, m, acc) {
  const key = msgKey(m.mailbox, m.uid, acc);
  const curAccId = state.current ? state.current.id : 0;
  // 切换上下文到邮件所属账号，确保回复/转发/移动到等操作归属正确
  if (acc && (!state.current || state.current.id !== acc)) {
    const target = state.accounts.find((a) => a.id === acc);
    if (target) {
      state.current = target;
      state.folders = state.foldersMap[acc] || [];
    }
  }
  try {
    if (act === 'reply' || act === 'replyAll' || act === 'forward') {
      const full = await api.get('/api/accounts/' + acc + '/message?mailbox=' +
        encodeURIComponent(m.mailbox) + '&uid=' + m.uid);
      await openCompose(act, full);
      return;
    } else if (act === 'read' || act === 'unread') {
      const wantRead = act === 'read';
      if (Boolean(m.seen) === wantRead) return;
      toast(wantRead ? '正在标记已读…' : '正在标记未读…', '', 0);
      await api.post('/api/accounts/' + acc + '/flags',
        { mailbox: m.mailbox, uids: [m.uid], op: act }, IMAP_OP_TIMEOUT);
      m.seen = wantRead;
      renderList();
      loadAllFolders();
      toast(wantRead ? '已标为已读' : '已标为未读', 'success');
    } else if (act === 'star' || act === 'unstar') {
      const wantStar = act === 'star';
      await api.post('/api/accounts/' + acc + '/flags',
        { mailbox: m.mailbox, uids: [m.uid], op: act }, IMAP_OP_TIMEOUT);
      m.flagged = wantStar;
      renderList();
      toast(wantStar ? '已添加星标' : '已取消星标', 'success');
    } else if (act === 'move') {
      const dest = await pickFolder('移动到哪个文件夹？', m.mailbox);
      if (!dest) return;
      toast('正在移动邮件…', '', 0);
      await api.post('/api/accounts/' + acc + '/move',
        { mailbox: m.mailbox, uids: [m.uid], dest }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter(
        (x) => !((x.accountId || curAccId) === acc && x.mailbox === m.mailbox && x.uid === m.uid));
      state.selected.delete(key);
      if (state.openKey === key) {
        state.openKey = null;
        clearLastOpen();
        renderReadingEmpty();
      }
      renderList();
      loadAllFolders();
      toast('已移动到「' + mailboxShortName(dest) + '」', 'success');
    } else if (act === 'mark-junk') {
      const folders = state.foldersMap[acc] || state.folders || [];
      const junk = folders.find((f) => isJunkFolder(f));
      if (!junk) {
        toast('该邮箱未找到垃圾邮件文件夹', 'error');
        return;
      }
      toast('正在移至垃圾邮件…', '', 0);
      await api.post('/api/accounts/' + acc + '/move',
        { mailbox: m.mailbox, uids: [m.uid], dest: junk.name }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter(
        (x) => !((x.accountId || curAccId) === acc && x.mailbox === m.mailbox && x.uid === m.uid));
      state.selected.delete(key);
      if (state.openKey === key) {
        state.openKey = null;
        clearLastOpen();
        renderReadingEmpty();
      }
      renderList();
      loadAllFolders();
      toast('已标记为垃圾邮件', 'success');
    } else if (act === 'not-junk') {
      const dest = inboxFolderName(acc);
      toast('正在移出垃圾邮件文件夹，请稍候…', '', 0);
      await api.post('/api/accounts/' + acc + '/move',
        { mailbox: m.mailbox, uids: [m.uid], dest }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter(
        (x) => !((x.accountId || curAccId) === acc && x.mailbox === m.mailbox && x.uid === m.uid));
      state.selected.delete(key);
      if (state.openKey === key) {
        state.openKey = null;
        clearLastOpen();
        renderReadingEmpty();
      }
      renderList();
      loadAllFolders();
      toast('已移出垃圾邮件文件夹至「收件箱」', 'success');
    } else if (act === 'not-junk-sender') {
      const dest = inboxFolderName(acc);
      const sender = String(m.fromAddr || '').trim().toLowerCase();
      if (!sender) {
        toast('该邮件缺少发件人地址，无法批量移出', 'error', 6000);
        return;
      }
      toast('正在将该发件人的所有邮件移出垃圾邮件文件夹，请稍候…', '', 0);
      const res = await api.post('/api/accounts/' + acc + '/move-sender',
        { mailbox: m.mailbox, fromAddr: m.fromAddr, dest }, IMAP_OP_TIMEOUT);
      const removed = state.messages.filter(
        (x) => (x.accountId || curAccId) === acc && x.mailbox === m.mailbox &&
          String(x.fromAddr || '').trim().toLowerCase() === sender);
      const removedKeys = new Set(
        removed.map((x) => msgKey(x.mailbox, x.uid, x.accountId || curAccId)));
      state.messages = state.messages.filter(
        (x) => !removedKeys.has(msgKey(x.mailbox, x.uid, x.accountId || curAccId)));
      for (const k of removedKeys) state.selected.delete(k);
      if (state.openKey && removedKeys.has(state.openKey)) {
        state.openKey = null;
        clearLastOpen();
        renderReadingEmpty();
      }
      renderList();
      loadAllFolders();
      const moved = Number(res && res.moved) || 0;
      toast(moved > 0
        ? `已将该发件人的 ${moved} 封邮件移出垃圾邮件文件夹至「收件箱」`
        : '该发件人在垃圾邮件文件夹中没有可移出的邮件', 'success');
    } else if (act === 'delete') {
      if (specialOfFolderName(m.mailbox, acc) === 'trash') {
        if (!window.confirm('邮件将被彻底删除，无法恢复。确定删除吗？')) return;
      }
      toast('正在删除，请稍候…', '', 0);
      await api.post('/api/accounts/' + acc + '/delete',
        { mailbox: m.mailbox, uids: [m.uid] }, IMAP_OP_TIMEOUT);
      state.messages = state.messages.filter(
        (x) => !((x.accountId || curAccId) === acc && x.mailbox === m.mailbox && x.uid === m.uid));
      state.selected.delete(key);
      if (state.openKey === key) {
        state.openKey = null;
        clearLastOpen();
        renderReadingEmpty();
      }
      renderList();
      loadAllFolders();
      toast('邮件已删除', 'success');
    }
  } catch (e) {
    toast('操作失败：' + e.message, 'error', 6000);
  }
}

function openMailContextMenu(x, y, itemEl, m, acc) {
  closeMailContextMenu();
  closePopover();

  itemEl.classList.add('is-ctx-target');
  mailCtxTargetEl = itemEl;

  const inJunk = isJunkMailbox(m.mailbox, acc);
  const menu = el('div', 'ctx-menu');
  menu.setAttribute('role', 'menu');
  menu.innerHTML =
    `<button type="button" class="ctx-item" data-ctx="reply" role="menuitem">${ICON.sent}<span>回复</span></button>
     <button type="button" class="ctx-item" data-ctx="replyAll" role="menuitem">${ICON.replyAll}<span>回复全部</span></button>
     <button type="button" class="ctx-item" data-ctx="forward" role="menuitem">${ICON.forward}<span>转发</span></button>
     <div class="ctx-sep" role="separator"></div>
     <button type="button" class="ctx-item" data-ctx="${m.seen ? 'unread' : 'read'}" role="menuitem">
       ${m.seen ? ICON.unread : ICON.read}<span>${m.seen ? '标为未读' : '标为已读'}</span>
     </button>
     <button type="button" class="ctx-item" data-ctx="${m.flagged ? 'unstar' : 'star'}" role="menuitem">
       ${ICON.star}<span>${m.flagged ? '取消星标' : '添加星标'}</span>
     </button>
     <button type="button" class="ctx-item" data-ctx="move" role="menuitem">${ICON.move}<span>移动到…</span></button>
     ${!inJunk ? `<button type="button" class="ctx-item" data-ctx="mark-junk" role="menuitem">${ICON.junk}<span>标记为垃圾邮件</span></button>` : ''}
     ${inJunk ? `<button type="button" class="ctx-item is-brand" data-ctx="not-junk" role="menuitem">
       ${ICON.notJunk}<span>这不是垃圾邮件</span>
     </button>` : ''}
     ${inJunk && m.fromAddr ? `<button type="button" class="ctx-item is-brand" data-ctx="not-junk-sender" role="menuitem" title="发件人：${esc(m.fromAddr)}">
        ${ICON.notJunk}<span>将发件人所有邮件移出垃圾箱</span>
     </button>` : ''}
     <div class="ctx-sep" role="separator"></div>
     <button type="button" class="ctx-item is-danger" data-ctx="delete" role="menuitem">
       ${ICON.trash}<span>${specialOfFolderName(m.mailbox, acc) === 'trash' ? '彻底删除' : '删除'}</span>
     </button>`;

  menu.addEventListener('click', (e) => {
    e.stopPropagation();
    const btn = e.target.closest('[data-ctx]');
    if (!btn || btn.disabled) return;
    const act = btn.dataset.ctx;
    closeMailContextMenu();
    mailContextAct(act, m, acc);
  });

  menu.style.left = x + 'px';
  menu.style.top = y + 'px';
  document.body.appendChild(menu);
  mailCtxMenu = menu;

  // 防止菜单超出视口右/下边界
  const rect = menu.getBoundingClientRect();
  const clampedX = Math.max(8, Math.min(x, window.innerWidth - rect.width - 8));
  const clampedY = Math.max(8, Math.min(y, window.innerHeight - rect.height - 8));
  menu.style.left = clampedX + 'px';
  menu.style.top = clampedY + 'px';
}

function openFolderContextMenu(x, y, accId, folderName) {
  closeMailContextMenu();
  closePopover();
  const sp = specialOfFolderName(folderName, accId);
  const isInbox = sp === 'inbox' || String(folderName).toUpperCase() === 'INBOX';
  if (isInbox) return;

  const isEmptyable = sp === 'trash' || sp === 'junk' || isJunkMailbox(folderName, accId);
  const isCustom = !sp && !isJunkMailbox(folderName, accId);
  if (!isEmptyable && !isCustom) return;

  const menu = el('div', 'ctx-menu');
  menu.setAttribute('role', 'menu');
  menu.innerHTML =
    (isEmptyable ? `<button type="button" class="ctx-item is-danger" data-fctx="empty" role="menuitem">${ICON.trash}<span>清空此文件夹</span></button>` : '') +
    (isCustom ? `<button type="button" class="ctx-item" data-fctx="rename" role="menuitem">${ICON.folder}<span>重命名文件夹</span></button>
                 <button type="button" class="ctx-item is-danger" data-fctx="delete" role="menuitem">${ICON.trash}<span>删除文件夹</span></button>` : '');

  menu.addEventListener('click', async (e) => {
    e.stopPropagation();
    const btn = e.target.closest('[data-fctx]');
    if (!btn) return;
    const act = btn.dataset.fctx;
    closeMailContextMenu();
    if (act === 'empty') {
      await emptyFolderFlow(accId, folderName);
    } else if (act === 'rename') {
      const curName = mailboxShortName(folderName);
      const next = window.prompt('输入新的文件夹名称：', curName);
      if (!next || !next.trim() || next.trim() === curName) return;
      try {
        toast('正在重命名文件夹…', '', 0);
        await api.put('/api/accounts/' + accId + '/folders', { oldName: folderName, newName: next.trim() });
        await loadAllFolders();
        toast('文件夹已重命名', 'success');
      } catch (err) {
        toast('重命名失败：' + err.message, 'error', 5000);
      }
    } else if (act === 'delete') {
      if (!window.confirm('确定删除文件夹「' + mailboxShortName(folderName) + '」？该文件夹内的邮件也将被移除。')) return;
      try {
        toast('正在删除文件夹…', '', 0);
        await api.del('/api/accounts/' + accId + '/folders?name=' + encodeURIComponent(folderName), IMAP_OP_TIMEOUT);
        await loadAllFolders();
        if (state.view.type === 'folder' && state.view.mailbox === folderName) {
          switchView({ type: 'folder', mailbox: 'INBOX' });
        }
        toast('文件夹已删除', 'success');
      } catch (err) {
        toast('删除失败：' + err.message, 'error', 5000);
      }
    }
  });

  menu.style.left = x + 'px';
  menu.style.top = y + 'px';
  document.body.appendChild(menu);
  mailCtxMenu = menu;
  const rect = menu.getBoundingClientRect();
  menu.style.left = Math.max(8, Math.min(x, window.innerWidth - rect.width - 8)) + 'px';
  menu.style.top = Math.max(8, Math.min(y, window.innerHeight - rect.height - 8)) + 'px';
}

async function emptyFolderFlow(accId, mailboxName) {
  if (!window.confirm('确定清空「' + mailboxShortName(mailboxName) + '」中的全部邮件吗？此操作无法恢复。')) return;
  try {
    toast('正在清空文件夹，请稍候…', '', 0);
    const res = await api.post('/api/accounts/' + accId + '/folders/empty', { mailbox: mailboxName }, IMAP_OP_TIMEOUT);
    await loadAllFolders();
    if (state.view.type === 'folder' && state.view.mailbox === mailboxName) {
      state.messages = [];
      renderList();
      renderReadingEmpty();
    }
    toast(`已清空 ${res && res.deleted ? res.deleted : 0} 封邮件`, 'success');
  } catch (err) {
    toast('清空失败：' + err.message, 'error', 6000);
  }
}

async function createFolderFlow(accId) {
  const name = window.prompt('请输入新文件夹名称：');
  if (!name || !name.trim()) return;
  try {
    toast('正在创建文件夹…', '', 0);
    await api.post('/api/accounts/' + accId + '/folders', { name: name.trim() }, IMAP_OP_TIMEOUT);
    await loadAllFolders();
    toast('已创建文件夹「' + name.trim() + '」', 'success');
  } catch (err) {
    toast('创建失败：' + err.message, 'error', 5000);
  }
}

function pickFolder(title, excludeMB) {
  closePopover();
  return new Promise((resolve) => {
    const box = el('div', 'account-menu');
    box.style.position = 'fixed';
    box.style.left = '50%';
    box.style.top = '50%';
    box.style.transform = 'translate(-50%, -50%)';
    box.style.right = 'auto';
    box.style.maxHeight = '60vh';
    box.style.minWidth = '260px';
    box.innerHTML = '<div style="font-size:12.5px;color:var(--faint);padding:6px 8px 9px">' + esc(title) + '</div>';

    const order = { inbox: 0, drafts: 1, sent: 2, junk: 3, trash: 4 };
    const folders = state.folders
      .filter((f) => f.name !== excludeMB && !/(^|\s)\\NoSelect(\s|$)/i.test(f.attrs))
      .sort((a, b) => (order[a.special] ?? 9) - (order[b.special] ?? 9));

    for (const f of folders) {
      const item = el('button', 'account-menu-item');
      item.innerHTML = `${folderIcon(f.special)}<span class="am-meta">
        <span class="am-name">${esc(mailboxShortName(f.name))}</span></span>`;
      item.addEventListener('click', () => {
        closePopover();
        resolve(f.name);
      });
      box.appendChild(item);
    }

    document.body.appendChild(box);
    state.popover = box;

    const onKey = (e) => {
      if (e.key === 'Escape') {
        closePopover();
        document.removeEventListener('keydown', onKey);
        resolve(null);
      }
    };
    document.addEventListener('keydown', onKey);

    box.addEventListener('click', (e) => e.stopPropagation());
    setTimeout(() => {
      document.addEventListener('click', function once() {
        if (state.popover === box) {
          closePopover();
          resolve(null);
        }
        document.removeEventListener('click', once);
      });
    }, 0);
  });
}

/* =====================================================================
   同步
   ===================================================================== */

async function manualSync() {
  const btn = $('#refreshBtn');
  btn.classList.add('is-spinning');
  try {
    await api.post('/api/accounts/' + state.current.id + '/sync');
    await Promise.all([loadFolders(), loadView(true)]);
    stopListSyncWatch();
    toast('同步完成', 'success');
  } catch (e) {
    if (e.message && e.message.includes('正在后台收取') && state.current) {
      watchCurrentSync(state.current.id);
      toast('正在后台同步邮件，请留意上方进度条', 'success');
    } else {
      toast('同步失败：' + e.message, 'error');
    }
  } finally {
    btn.classList.remove('is-spinning');
  }
}

/* =====================================================================
   通讯录
   ===================================================================== */

const CONTACT_ICON = '<svg viewBox="0 0 24 24" width="64" height="64" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/></svg>';

// 同步范围标签的选中态（.is-on）与 state.searchScopes 一致
function syncScopeUI() {
  $('#scopePop').querySelectorAll('.scope-tag').forEach((t) => {
    t.classList.toggle('is-on', state.searchScopes.includes(t.dataset.scope));
  });
}

async function openContacts() {
  exitSelectMode();
  state.mode = 'contacts';
  state.contactOpen = null;
  document.body.classList.add('contacts-mode');
  $('#listFilterBar')?.classList.add('is-hidden');
  $('#listTitle').textContent = '通讯录';
  $('#listAcc').hidden = true;
  $('#listCount').textContent = '';
  $('#searchBtn').title = '搜索联系人';
  const ra = $('#readAllBtn');
  if (ra) ra.style.display = 'none';
  $('#searchInput').value = '';
  $('#searchInput').placeholder = '搜索联系人';
  state.openKey = null;
  document.body.classList.remove('reading-active');
  await loadContacts();
  renderContactEmpty();
  syncActiveTab();
}

function exitContacts() {
  if (state.mode !== 'contacts') return;
  state.mode = 'mail';
  state.contactOpen = null;
  document.body.classList.remove('contacts-mode', 'reading-active');
  $('#searchBtn').title = '搜索邮件';
  $('#searchInput').placeholder = '搜索邮件';
  updateListHeading();
  syncActiveTab();
}

async function loadContacts(q) {
  try {
    state.contacts = await api.get('/api/contacts' + (q ? '?q=' + encodeURIComponent(q) : ''));
    renderContactList();
    if (state.contactOpen) {
      const still = state.contacts.find((c) => c.id === state.contactOpen);
      if (still) renderContactDetail(still);
      else { state.contactOpen = null; renderContactEmpty(); }
    }
  } catch (e) {
    toast(e.message, 'error');
  }
}

function contactTag(c) {
  if (c.source === 'carddav') return '<span class="ct-tag">邮箱</span>';
  if (c.source === 'auto') return '<span class="ct-tag ct-tag-auto">自动</span>';
  return '';
}

function renderContactList() {
  const box = $('#listScroll');
  box.innerHTML = '';
  $('#listCount').textContent = state.contacts.length ? state.contacts.length + ' 位' : '';

  if (!state.contacts.length) {
    const empty = el('div', 'list-empty');
    empty.innerHTML = '<div class="contacts-empty-ic">' + CONTACT_ICON + '</div>' +
      '<div class="le-title">还没有联系人</div>' +
      '<div class="le-sub">可从邮箱服务器同步，也可手动新建</div>';
    box.appendChild(empty);
    return;
  }

  state.contacts.forEach((c) => {
    const nm = c.name || c.email.split('@')[0];
    const row = el('div', 'contact-item' + (state.contactOpen === c.id ? ' is-open' : ''));
    row.dataset.cid = c.id;
    row.innerHTML = avatarHTML(nm, 'av-md') +
      '<div class="ct-body"><div class="ct-name">' + esc(nm) + contactTag(c) +
      '</div><div class="ct-email">' + esc(c.email) + '</div></div>';
    box.appendChild(row);
  });
}

function renderContactEmpty() {
  $('#reading').innerHTML =
    '<div class="reading-empty">' +
    '<div class="re-art contacts-empty-ic">' + CONTACT_ICON + '</div>' +
    '<div class="re-title">选择一位联系人</div>' +
    '<div class="re-sub">查看资料、写邮件或编辑信息</div>' +
    '<div class="re-actions">' +
    '<button class="btn btn-primary" data-act="new-contact">新建联系人</button>' +
    '<button class="btn btn-ghost" data-act="sync-contacts">同步邮箱联系人</button>' +
    '</div></div>';
}

function openContactDetail(id) {
  state.contactOpen = id;
  renderContactList();
  const c = state.contacts.find((x) => x.id === id);
  if (c) {
    renderContactDetail(c);
    document.body.classList.add('reading-active'); // 窄屏时覆盖列表
  }
}

function renderContactDetail(c) {
  const nm = c.name || c.email.split('@')[0];
  const sourceTag = c.source === 'carddav'
    ? '<div class="cd-source">来自邮箱 · 由服务器管理</div>'
    : (c.source === 'auto' ? '<div class="cd-source">从往来邮件自动采集</div>' : '');
  const field = (label, val) => val
    ? '<div class="cd-field"><span class="cdf-label">' + label +
      '</span><span class="cdf-val">' + esc(val) + '</span></div>' : '';
  const readonly = c.source === 'carddav';

  $('#reading').innerHTML = '<div class="reading-scroll"><div class="contact-detail">' +
    '<div class="cd-topbar"><button type="button" class="reading-back" data-back title="返回列表">' +
    '<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6"/></svg>' +
    '</button></div>' +
    avatarHTML(nm, 'av-xl') +
    '<h2 class="cd-name-h">' + esc(nm) + '</h2>' +
    sourceTag +
    '<div class="cd-actions"><button class="btn btn-primary" data-act="mail-contact">写邮件</button>' +
    (readonly ? '' :
      '<button class="btn btn-ghost" data-act="edit-contact">编辑</button>' +
      '<button class="btn btn-text-danger" data-act="delete-contact">删除</button>') +
    '</div>' +
    '<div class="cd-fields">' +
    field('邮箱', c.email) + field('电话', c.phone) +
    field('公司', c.company) + field('备注', c.note) +
    '</div></div></div>';
}

function editContactForm(id) {
  if (id) {
    const c = state.contacts.find((x) => x.id === id);
    if (!c) return;
    if (c.source === 'carddav') {
      toast('邮箱联系人由服务器管理，不能在本地编辑', 'error');
      return;
    }
  }
  const c = id ? state.contacts.find((x) => x.id === id) : null;
  const val = (k) => (c && c[k]) ? esc(c[k]) : '';

  $('#reading').innerHTML = '<div class="reading-scroll"><form class="contact-form" id="contactForm">' +
    '<div class="cf-topbar"><button type="button" class="reading-back" data-cfback title="返回">' +
    '<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><path d="m15 18-6-6 6-6"/></svg>' +
    '</button></div>' +
    '<h2 class="cf-title">' + (c ? '编辑联系人' : '新建联系人') + '</h2>' +
    '<label class="cf-label">姓名<input type="text" id="cfName" value="' + val('name') + '"/></label>' +
    '<label class="cf-label">邮箱 *<input type="email" id="cfEmail" value="' + val('email') + '"/></label>' +
    '<label class="cf-label">电话<input type="text" id="cfPhone" value="' + val('phone') + '"/></label>' +
    '<label class="cf-label">公司<input type="text" id="cfCompany" value="' + val('company') + '"/></label>' +
    '<label class="cf-label">备注<textarea id="cfNote" rows="3">' + val('note') + '</textarea></label>' +
    '<div class="cf-actions"><button type="submit" class="btn btn-primary">保存</button>' +
    '<button type="button" class="btn btn-ghost" id="cfCancel">取消</button></div>' +
    '</form></div>';

  document.body.classList.add('reading-active'); // 窄屏时显示详情栏
  setTimeout(() => $('#cfName').focus(), 50);
}

async function submitContactForm() {
  const body = {
    name: $('#cfName').value.trim(),
    email: $('#cfEmail').value.trim(),
    phone: $('#cfPhone').value.trim(),
    company: $('#cfCompany').value.trim(),
    note: $('#cfNote').value.trim(),
  };
  if (!body.email || !EMAIL_RE.test(body.email)) {
    toast('请填写正确的邮箱地址', 'error');
    $('#cfEmail').focus();
    return;
  }
  const editing = state.contacts.find((x) => x.id === state.contactOpen);
  try {
    if (editing) {
      await request('PUT', '/api/contacts/' + editing.id, body);
      toast('联系人已更新', 'success');
    } else {
      const saved = await api.post('/api/contacts', body);
      state.contactOpen = saved.id;
      toast('联系人已创建', 'success');
    }
    await loadContacts($('#searchInput').value.trim());
    if (state.contactOpen) {
      const c = state.contacts.find((x) => x.id === state.contactOpen);
      if (c) renderContactDetail(c);
    }
  } catch (e) {
    toast(e.message, 'error');
  }
}

async function deleteContactFlow(id) {
  if (!window.confirm('确定删除这个联系人吗？')) return;
  try {
    await api.del('/api/contacts/' + id);
    state.contactOpen = null;
    toast('联系人已删除', 'success');
    await loadContacts($('#searchInput').value.trim());
    renderContactEmpty();
    document.body.classList.remove('reading-active');
  } catch (e) {
    toast(e.message, 'error');
  }
}

async function syncServerContacts() {
  if (!state.current) return;
  toast('正在从邮箱服务器同步联系人…');
  try {
    const r = await api.post('/api/accounts/' + state.current.id + '/contacts/sync');
    toast('已同步 ' + r.synced + ' 位联系人', 'success');
    if (state.mode === 'contacts') {
      await loadContacts($('#searchInput').value.trim());
    }
  } catch (e) {
    toast('同步失败：' + e.message, 'error');
  }
}

// 把"添加到通讯录"按钮置为已添加的禁用态
function setContactBtnAdded(btn) {
  btn.classList.add('is-added');
  btn.disabled = true;
  btn.textContent = '已添加到通讯录';
}

// 把当前邮件的发件人加入通讯录
async function addSenderToContacts(btn) {
  const k = parseOpenKey();
  if (!k) return;
  const m = state.messages.find(
    (x) => x.accountId === k.acc && x.mailbox === k.mb && x.uid === k.uid);
  if (!m || !m.fromAddr) return;
  try {
    await api.post('/api/contacts', { name: m.fromName || '', email: m.fromAddr });
    toast('已添加到通讯录', 'success');
    if (btn) setContactBtnAdded(btn);
  } catch (e) {
    toast(e.message, 'error');
  }
}

/* =====================================================================
   事件绑定
   ===================================================================== */

function bindEvents() {
  // 客户端更新提示条的关闭按钮与不支持平台提示
  $('#updateBarClose').addEventListener('click', () => {
    const bar = $('#updateBar');
    if (bar.dataset.latest) localStorage.setItem('notifierUpdateDismissed', bar.dataset.latest);
    bar.classList.add('is-hidden');
  });
  $('#downloadClientBtn')?.addEventListener('click', (e) => {
    const b = e.currentTarget;
    if (b.dataset.available === '0') {
      e.preventDefault();
      toast(`当前暂未发布适用于 ${b.dataset.platform} 的客户端，目前仅支持 Windows`, 'error', 5000);
    }
  });

  // 写信窗口的三个收件人字段
  rfTo = new RecipientField('rfTo');
  rfCc = new RecipientField('rfCc');
  rfBcc = new RecipientField('rfBcc');

  // 侧边栏版本号旁的问题反馈入口
  $('#feedbackBtn').addEventListener('click', openFeedbackCompose);

  // 邮箱连接状态提示窗口
  $('#healthClose').addEventListener('click', closeHealthDialog);
  $('#healthDone').addEventListener('click', closeHealthDialog);
  $('#healthRecheck').addEventListener('click', recheckHealth);
  $('#healthModal').addEventListener('mousedown', (e) => {
    if (e.target === $('#healthModal')) closeHealthDialog();
  });

  // 侧边栏邮箱拖拽排序
  bindAccDrag();
  /* 认证：登录 / 注册 */
  $('#tabLogin').addEventListener('click', () => switchAuthTab('login'));
  $('#tabRegister').addEventListener('click', () => switchAuthTab('register'));
  $('#loginForm').addEventListener('submit', (e) => { e.preventDefault(); submitAuth('login'); });
  $('#registerForm').addEventListener('submit', (e) => { e.preventDefault(); submitAuth('register'); });
  $('#logoutBtn').addEventListener('click', () => {
    if (window.confirm('确定退出登录吗？')) logout();
  });

  /* 添加账号 */
  $('#addForm').addEventListener('submit', submitAddAccount);
  // 添加邮箱表单的主题色选择
  $('#fColorPick').addEventListener('click', (e) => {
    const dot = e.target.closest('.color-dot[data-color-idx]');
    if (!dot) return;
    state.newAccColor = parseInt(dot.dataset.colorIdx, 10);
    for (const d of $('#fColorPick').querySelectorAll('.color-dot')) d.classList.toggle('is-active', d === dot);
  });
  $('#fEmail').addEventListener('input', () => {
    const email = $('#fEmail').value.trim();
    const hint = $('#presetHint');
    const h = detectHint(email);
    if (!h) { hint.classList.add('is-hidden'); } else {
      hint.innerHTML = h.text;
      hint.classList.remove('is-hidden');
    }
    // 识别到服务商则把服务器参数预填到手动设置里，未识别则留空
    fillAdvancedFromEmail(email);
    // Outlook 域名：隐藏密码输入框与密码登录按钮，改为 Microsoft 授权按钮
    const domain = ($('#fEmail').value.split('@')[1] || '').toLowerCase();
    const isOutlook = ['outlook.com', 'hotmail.com', 'live.com', 'msn.com'].includes(domain);
    $('#outlookOAuthBtn').style.display = isOutlook ? 'flex' : 'none';
    $('#addSubmit').style.display = isOutlook ? 'none' : 'flex';
    $('#fPasswordField').style.display = isOutlook ? 'none' : '';
    if (isOutlook) {
      $('#fPassword').required = false;
      $('#fPassword').value = '';
    } else {
      $('#fPassword').required = true;
    }
  });
  $('#outlookOAuthBtn').addEventListener('click', startOutlookOAuth);
  $('#advancedToggle').addEventListener('click', () => {
    const box = $('#advancedBox');
    const open = box.classList.toggle('is-hidden') === false;
    $('#advancedToggle').textContent = (open ? '收起手动设置 ▴' : '手动设置服务器参数 ▾');
  });

  /* 侧边栏 */
  $('#composeBtn').addEventListener('click', () => openCompose('new'));
  $('#settingsBtn').addEventListener('click', openSettings);
  $('#contactsBtn').addEventListener('click', openContacts);
  $('#newContactBtn').addEventListener('click', () => editContactForm(null));

  let contactSearchTimer = null;

  /* 搜索按钮：点击展开/收起搜索面板 */
  $('#searchBtn').addEventListener('click', (e) => {
    e.stopPropagation();
    const modal = $('#searchModal');
    const isOpen = !modal.hidden;
    if (isOpen) { modal.hidden = true; return; }
    modal.hidden = false;
    if (state.mode === 'contacts') {
      $('#searchInput').placeholder = '输入姓名或邮箱…';
      $('#scopePop').style.display = 'none';
    } else {
      $('#searchInput').placeholder = '输入关键字…';
      $('#scopePop').style.display = '';
    }
    setTimeout(() => $('#searchInput').focus(), 50);
  });
  // 点击面板外部关闭
  document.addEventListener('click', (e) => {
    const modal = $('#searchModal');
    if (modal.hidden) return;
    if (modal.contains(e.target) || e.target.closest('#searchBtn')) return;
    modal.hidden = true;
  });
  // 面板内点击不冒泡触发关闭
  $('#searchModal').addEventListener('click', (e) => e.stopPropagation());

  $('#searchInput').addEventListener('keydown', (e) => {
    if (e.key === 'Enter') doSearch();
  });
  $('#searchGo').addEventListener('click', doSearch);

  function doSearch() {
    const q = $('#searchInput').value.trim();
    if (state.mode === 'contacts') {
      loadContacts(q);
    } else if (q) {
      switchView({ type: 'search', q });
    } else {
      switchView({ type: 'folder', mailbox: state.view.type === 'folder' ? state.view.mailbox : 'INBOX' });
    }
    $('#searchModal').hidden = true;
  }

  // 范围标签：点击选中，再点击取消
  $('#scopePop').addEventListener('click', (e) => {
    const tag = e.target.closest('.scope-tag');
    if (!tag) return;
    const sc = tag.dataset.scope;
    const i = state.searchScopes.indexOf(sc);
    if (i >= 0) state.searchScopes.splice(i, 1);
    else state.searchScopes.push(sc);
    syncScopeUI();
    updateListHeading();
    if (state.view.type === 'search') loadView(true);
  });

  $('#folderNav').addEventListener('click', async (e) => {
    const newF = e.target.closest('[data-new-folder]');
    if (newF) {
      e.preventDefault();
      e.stopPropagation();
      createFolderFlow(parseInt(newF.dataset.newFolder, 10));
      return;
    }
    const warn = e.target.closest('[data-health-acc]');
    if (warn) {
      e.preventDefault();
      e.stopPropagation();
      openHealthDialog(parseInt(warn.dataset.healthAcc, 10));
      return;
    }
    const uBtn = e.target.closest('[data-unified]');
    if (uBtn) {
      closeDrawer();
      switchView({ type: 'unified', kind: uBtn.dataset.unified });
      return;
    }
    const head = e.target.closest('[data-acc-head]');
    if (head) {
      const id = parseInt(head.dataset.accHead, 10);
      if (state.collapsedAccs.has(id)) state.collapsedAccs.delete(id);
      else state.collapsedAccs.add(id);
      saveCollapsedAccs();
      renderFolders();
      return;
    }
    const starBtn = e.target.closest('[data-starred]');
    const folderBtn = e.target.closest('[data-folder]');
    const btn = starBtn || folderBtn;
    if (!btn) return;
    closeDrawer();

    // 点击的文件夹属于哪个账号？不同则先切换上下文
    const accId = parseInt(btn.dataset.acc, 10);
    if (state.current && accId && accId !== state.current.id) {
      const acc = state.accounts.find((a) => a.id === accId);
      if (acc) {
        const switched = !state.current || state.current.id !== acc.id;
        state.current = acc;
        state.folders = state.foldersMap[accId] || [];
        if (switched) watchCurrentSync(acc.id);
      }
    }

    if (starBtn) {
      switchView({ type: 'starred' });
    } else {
      switchView({ type: 'folder', mailbox: folderBtn.dataset.folder });
    }
  });

  /* 移动端：抽屉与底部标签栏 */
  $('#mobileMenuBtn').addEventListener('click', openDrawer);
  $('#drawerMask').addEventListener('click', closeDrawer);
  $('#mobileTabbar').addEventListener('click', async (e) => {
    const b = e.target.closest('.mtab');
    if (!b) return;
    const tab = b.dataset.tab;
    if (tab === 'settings') {
      openSettings();
    } else if (tab === 'contacts') {
      await openContacts();
    } else {
      if (state.mode === 'contacts') exitContacts();
      if (document.body.classList.contains('reading-active')) goBackFromReading();
    }
    syncActiveTab();
  });

  /* 列表头部 */
  $('#refreshBtn').addEventListener('click', manualSync);
  $('#readAllBtn').addEventListener('click', markAllReadFlow);
  $('#editModeBtn').addEventListener('click', () => {
    if (state.selectMode) exitSelectMode();
    else enterSelectMode();
  });
  $('#doneSelectBtn').addEventListener('click', exitSelectMode);
  $('#backBtn').addEventListener('click', goBackFromReading);

  /* 列表点击（事件委托） */
  $('#listScroll').addEventListener('click', async (e) => {
    // 通讯录模式
    if (state.mode === 'contacts') {
      const ct = e.target.closest('.contact-item');
      if (ct) openContactDetail(Number(ct.dataset.cid));
      return;
    }

    const item = e.target.closest('.mail-item');
    if (!item) return;
    const mb = item.dataset.mb;
    const uid = parseInt(item.dataset.uid, 10);
    const acc = parseInt(item.dataset.acc, 10) || (state.current ? state.current.id : 0);

    const check = e.target.closest('.item-check');
    if (check) {
      const key = msgKey(mb, uid, acc);
      if (check.checked) state.selected.set(key, { mailbox: mb, uid, acc });
      else state.selected.delete(key);
      updateSelectBar();
      return;
    }

    // 编辑模式：点击邮件行任意位置切换勾选（星标按钮除外）
    if (state.selectMode && !e.target.closest('[data-star]')) {
      const key = msgKey(mb, uid, acc);
      if (state.selected.has(key)) state.selected.delete(key);
      else state.selected.set(key, { mailbox: mb, uid, acc });
      renderList();
      return;
    }

    // 跨账号搜索结果：点击前先把上下文切到邮件所属账号，
    // 后续星标/移动/删除等操作都以该账号为准（与点文件夹切换一致）。
    if (state.current && acc && acc !== state.current.id) {
      const target = state.accounts.find((a) => a.id === acc);
      if (target) {
        state.current = target;
        state.folders = state.foldersMap[acc] || [];
      }
    }

    const star = e.target.closest('[data-star]');
    if (star) {
      const cached = state.messages.find(
        (x) => x.accountId === acc && x.mailbox === mb && x.uid === uid);
      toggleStar(mb, uid, cached ? cached.flagged : false);
      return;
    }

    if (!check) await openMessage(mb, uid, acc);
  });

  /* 屏蔽页面默认鼠标右键；邮件列表项或文件夹上弹出自定义右键菜单 */
  document.addEventListener('contextmenu', (e) => {
    e.preventDefault();
    const folderEl = e.target.closest && e.target.closest('#folderNav .folder-item[data-folder]');
    if (folderEl) {
      const fAcc = parseInt(folderEl.dataset.acc, 10);
      const fName = folderEl.dataset.folder;
      if (fAcc && fName) openFolderContextMenu(e.clientX, e.clientY, fAcc, fName);
      return;
    }
    if (state.mode === 'contacts') {
      closeMailContextMenu();
      return;
    }
    const item = e.target.closest && e.target.closest('#listScroll .mail-item');
    if (!item) {
      closeMailContextMenu();
      return;
    }
    const mb = item.dataset.mb;
    const uid = parseInt(item.dataset.uid, 10);
    const curAccId = state.current ? state.current.id : 0;
    const acc = parseInt(item.dataset.acc, 10) || curAccId;
    const m = state.messages.find(
      (x) => (x.accountId || curAccId) === acc && x.mailbox === mb && x.uid === uid);
    if (!m) {
      closeMailContextMenu();
      return;
    }
    openMailContextMenu(e.clientX, e.clientY, item, m, acc);
  });
  document.addEventListener('click', (e) => {
    if (mailCtxMenu && !mailCtxMenu.contains(e.target)) closeMailContextMenu();
  });
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') closeMailContextMenu();
  });
  window.addEventListener('resize', closeMailContextMenu);
  $('#listScroll').addEventListener('scroll', closeMailContextMenu);

  /* 全选 */
  $('#checkAll').addEventListener('change', (e) => {
    const on = e.target.checked;
    state.selected.clear();
    if (on) {
      for (const m of state.messages) {
        state.selected.set(msgKey(m.mailbox, m.uid, m.accountId),
          { mailbox: m.mailbox, uid: m.uid, acc: m.accountId });
      }
    }
    renderList();
  });

  /* 批量操作 */
  $('#selectBar').addEventListener('click', (e) => {
    const b = e.target.closest('[data-bulk]');
    if (b) bulkOp(b.dataset.bulk);
  });

  /* 阅读工具栏 */
  $('#reading').addEventListener('click', (e) => {
    // 窄屏：返回列表
    if (e.target.closest('[data-back]')) { goBackFromReading(); return; }

    // 添加发件人到通讯录
    const addBtn = e.target.closest('[data-addcontact]');
    if (addBtn) { addSenderToContacts(addBtn); return; }

    // 通讯录相关动作（空状态 / 详情页）
    const cAct = e.target.closest(
      '[data-act="new-contact"],[data-act="sync-contacts"],' +
      '[data-act="mail-contact"],[data-act="edit-contact"],[data-act="delete-contact"]');
    if (cAct) {
      const act = cAct.dataset.act;
      if (act === 'new-contact') { editContactForm(null); return; }
      if (act === 'sync-contacts') { syncServerContacts(); return; }
      const c = state.contacts.find((x) => x.id === state.contactOpen);
      if (!c) return;
      if (act === 'mail-contact') {
        openCompose('new').then(() => rfTo.add(c.name, c.email));
      } else if (act === 'edit-contact') {
        editContactForm(c.id);
      } else if (act === 'delete-contact') {
        deleteContactFlow(c.id);
      }
      return;
    }

    // 联系人表单取消（含顶部返回按钮）
    if (e.target.closest('#cfCancel') || e.target.closest('[data-cfback]')) {
      const c = state.contacts.find((x) => x.id === state.contactOpen);
      if (c) renderContactDetail(c);
      else { renderContactEmpty(); document.body.classList.remove('reading-active'); }
      return;
    }

    // 附件在线预览
    const pBtn = e.target.closest('[data-att-preview]');
    if (pBtn) {
      e.preventDefault();
      openAttachmentPreview(pBtn.dataset.attPreview, pBtn.dataset.attUrl, pBtn.dataset.attDl, pBtn.dataset.attName);
      return;
    }

    // 会话排序切换（正序 / 倒序）
    const tOrder = e.target.closest('[data-thread-order]');
    if (tOrder) {
      const next = tOrder.dataset.threadOrder === 'desc' ? 'desc' : 'asc';
      if (state.threadOrder !== next) {
        state.threadOrder = next;
        try { localStorage.setItem('varmail_thread_order', next); } catch (_) {}
        renderThreadReading();
      }
      return;
    }

    // 会话卡片内的单封邮件操作
    const tAct = e.target.closest('[data-thread-act]');
    if (tAct) {
      e.stopPropagation();
      threadCardAct(tAct.dataset.threadAct, Number(tAct.dataset.tidx), tAct);
      return;
    }

    // 会话卡片展开/折叠
    const tToggle = e.target.closest('[data-thread-toggle]');
    if (tToggle) {
      toggleThreadCard(Number(tToggle.dataset.threadToggle));
      return;
    }

    const act = e.target.closest('[data-act]');
    if (act) { readingAct(act.dataset.act); return; }

    const star = e.target.closest('[data-star]');
    if (star && state.openKey) {
      const k = parseOpenKey();
      if (k) {
        const cached = state.messages.find(
          (x) => x.accountId === k.acc && x.mailbox === k.mb && x.uid === k.uid);
        toggleStar(k.mb, k.uid, cached ? cached.flagged : false);
      }
    }
  });

  // 联系人表单提交
  $('#reading').addEventListener('submit', (e) => {
    if (e.target.closest('#contactForm')) {
      e.preventDefault();
      submitContactForm();
    }
  });

  /* 写信 */
  $('#composeClose').addEventListener('click', () => closeCompose(false));
  $('#composeMinBtn').addEventListener('click', minimizeCompose);
  $('#composeMaxBtn').addEventListener('click', toggleMaximizeCompose);
  $('#composeDock').addEventListener('click', (e) => {
    if (e.target.closest('#composeDockClose')) {
      e.stopPropagation();
      closeCompose(false);
      return;
    }
    restoreCompose();
  });
  $('#cSubject').addEventListener('input', () => { state.composeDirty = true; });
  $('#undoSendBtn').addEventListener('click', cancelUndoSend);
  $('#composeBtn').addEventListener('click', closeDrawer);
  $('#cFromTrigger').addEventListener('click', toggleFromDropdown);
  document.addEventListener('click', (e) => {
    if (!$('#cFromPicker').contains(e.target)) closeFromDropdown();
  });
  enableComposeDrag();
  $('#ccToggle').addEventListener('click', () => {
    const cc = $('#ccRow').classList.toggle('is-hidden') === false;
    $('#bccRow').classList.toggle('is-hidden', !cc);
    if (cc) rfCc.focus();
  });
  $('#attachBtn').addEventListener('click', () => $('#attachInput').click());
  $('#attachInput').addEventListener('change', (e) => {
    for (const f of e.target.files) state.composeFiles.push(f);
    e.target.value = '';
    renderComposeAtts();
  });
  $('#composeAtts').addEventListener('click', (e) => {
    const b = e.target.closest('[data-rm]');
    if (b) {
      state.composeFiles.splice(parseInt(b.dataset.rm, 10), 1);
      renderComposeAtts();
    }
  });
  $('#sendBtn').addEventListener('click', submitSend);
  $('#draftBtn').addEventListener('click', submitDraft);

  /* 设置 */
  const closeSettings = () => {
    $('#settingsModal').classList.add('is-hidden');
    stopSyncProgressTimer();
    syncActiveTab();
  };
  $('#settingsClose').addEventListener('click', closeSettings);
  $('#settingsBack').addEventListener('click', closeSettings);
  $('#addAnotherBtn').addEventListener('click', () => {
    $('#settingsModal').classList.add('is-hidden');
    stopSyncProgressTimer();
    showWelcome();
  });
  $('#welcomeBack').addEventListener('click', backFromWelcome);
  $('#settingsBody').addEventListener('click', (e) => {
    const apply = e.target.closest('#applyDataDir');
    if (apply) { applyDataDirFlow(apply); return; }
    const sig = e.target.closest('[data-sig-save]');
    if (sig) { saveSignatureFlow(parseInt(sig.dataset.sigSave, 10), sig); return; }
    const cfg = e.target.closest('[data-cfg-save]');
    if (cfg) { saveAccountConfigFlow(parseInt(cfg.dataset.cfgSave, 10), cfg); return; }
    const rs = e.target.closest('[data-range-sync]');
    if (rs) { historySyncFlow(parseInt(rs.dataset.rangeSync, 10), rs); return; }
    const nm = e.target.closest('[data-naming-save]');
    if (nm) { saveNamingFlow(parseInt(nm.dataset.namingSave, 10), nm); return; }
    // 主题色色点：点击即保存（复用 naming 接口，仅携带 color 字段）
    const cd = e.target.closest('.color-dot[data-color-idx][data-acc-id]');
    if (cd) { saveColorFlow(parseInt(cd.dataset.accId, 10), parseInt(cd.dataset.colorIdx, 10), cd); return; }
    const b = e.target.closest('[data-remove-id]');
    if (b) removeAccount(parseInt(b.dataset.removeId, 10), b);
  });

  // 保存主题色：更新本地状态并同步侧边栏头像、列表徽标、设置页色点选中态
  async function saveColorFlow(id, idx, dot) {
    const pick = dot.closest('[data-color-pick]');
    try {
      await api.post('/api/accounts/' + id + '/naming', { color: idx });
      const acc = state.accounts.find((a) => a.id === id);
      if (acc) acc.color = idx;
      if (state.current && state.current.id === id) state.current.color = idx;
      if (pick) {
        for (const d of pick.querySelectorAll('.color-dot')) d.classList.toggle('is-active', d === dot);
      }
      toast('主题色已更新', 'success');
      renderFolders();
      renderSettings();
      updateListHeading();
    } catch (err) {
      toast(err.message || '主题色保存失败', 'error');
    }
  }

  async function saveNamingFlow(id, btn) {
    const remarkEl = $('#remarkInput-' + id);
    const dnEl = $('#dnInput-' + id);
    if (!remarkEl || !dnEl) return;
    const remark = remarkEl.value.trim();
    const displayName = dnEl.value.trim();
    try {
      await api.post('/api/accounts/' + id + '/naming', { remark, displayName });
      const acc = state.accounts.find((a) => a.id === id);
      if (acc) { acc.remark = remark; acc.displayName = displayName; }
      if (state.current && state.current.id === id) {
        state.current.remark = remark;
        state.current.displayName = displayName;
      }
      btn.textContent = '已保存';
      setTimeout(() => { btn.textContent = '保存名称'; }, 1500);
      toast('名称已保存', 'success');
      renderFolders();
      if (!$('#settingsModal').classList.contains('is-hidden')) renderSettings();
    } catch (e) {
      toast(e.message, 'error');
    }
  }

  /* 设置界面「收取历史邮件」：按所选时间段后台补收 */
  async function historySyncFlow(id, btn) {
    const sel = document.getElementById('rangeSel-' + id);
    if (!sel) return;
    const rang = sel.value;
    btn.disabled = true;
    btn.textContent = '处理中…';
    try {
      const r = await api.post('/api/accounts/' + id + '/history-sync', { range: rang });
      const acc = state.accounts.find((a) => a.id === id);
      if (r.started) {
        if (acc) { acc.syncRange = rang; }
        toast('已开始收取' + rangeName(rang) + '的邮件，请稍候', 'success');
        // 重启进度轮询（打开面板时若无收取任务轮询已停）
        if (acc) startSyncProgressTimer(acc);
        if (state.current && state.current.id === id) watchCurrentSync(id);
      } else {
        // reason=covered：已收取范围已覆盖所选范围，无需重复收取
        if (acc) { acc.syncRange = rang; }
        updateRangeHint(acc || { maxSyncedRange: r.maxSyncedRange });
        toast('该邮箱已收取过' + rangeName(rang) + '范围的邮件，无需重复收取');
      }
    } catch (e) {
      toast(e.message, 'error');
    } finally {
      btn.disabled = false;
      btn.textContent = '立即收取';
    }
  }

  /* 设置弹窗仅允许点击关闭按钮关闭，禁止点击外侧遮罩误关 */

  /* 全局点击：关闭浮层 */
  document.addEventListener('click', (e) => {
    if (!e.target.closest('#accountMenu')) {
      $('#accountMenu').classList.add('is-hidden');
    }
  });

  /* ESC 关闭 */
  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      if (document.body.classList.contains('drawer-open')) { closeDrawer(); return; }
      if (!$('#composeModal').classList.contains('is-hidden')) closeCompose();
      if (!$('#healthModal').classList.contains('is-hidden')) closeHealthDialog();
      closePopover();
    }
  });

  /* 定时轻量刷新（读本地缓存，后端有后台同步） */
  setInterval(async () => {
    if (!state.current || $('#composeModal').classList.contains('is-hidden') === false) return;
    try {
      await loadFolders();
      await loadView(true);
    } catch (_) { /* 忽略后台刷新错误 */ }
  }, 4 * 60 * 1000);

  /* 客户端更新定时检查（实际首轮调用在登录后的 init() 中触发，未登录时不请求） */
  setInterval(checkNotifierUpdate, 5 * 60 * 1000);

  bindExtraEvents();
}

/* ---------------- 客户端更新检查 ---------------- */

/* 四段式版本号转数组。
   兼容旧版客户端上报的单数字（如 "8" → 0.0.0.8）与三段式（如 "1.2.8" → 0.1.2.8），
   以便切换到四段式编号（1.0.0.0 起）后旧客户端仍能被判定为需要更新。 */
function semverTuple(s) {
  const parts = String(s || '').split('.');
  const n = parts.map((x) => parseInt(x, 10) || 0);
  if (parts.length === 1) return [0, 0, 0, n[0] || 0];
  if (parts.length === 3) return [0, n[0] || 0, n[1] || 0, n[2] || 0];
  return [n[0] || 0, n[1] || 0, n[2] || 0, n[3] || 0];
}

// semverLt 判断 a 是否低于 b。
function semverLt(a, b) {
  const x = semverTuple(a), y = semverTuple(b);
  for (let i = 0; i < 4; i += 1) if (x[i] !== y[i]) return x[i] < y[i];
  return false;
}

/* 单独拉服务端版本号写进侧边栏底部。
   登录后立即调用一次；失败时启动 5s 重试，避免首屏显示占位符「—」。
   与 checkNotifierUpdate 解耦，避免该函数的网络异常影响版本号展示。 */
async function loadServerVer() {
  if (!state.user) return;
  const sv = $('#serverVer');
  if (!sv) return;
  try {
    const d = await api.get('/api/notifier/client-version');
    if (d && d.server) sv.textContent = String(d.server);
  } catch (_) {
    // 第一次登录时偶发网络未就绪：仍处于登录态时 5 秒后重试一次
    if (state.user) setTimeout(loadServerVer, 5000);
  }
}

async function detectBrowserPlatform() {
  let os = 'windows';
  let arch = 'amd64';
  try {
    const ua = (navigator.userAgent || '').toLowerCase();
    const plat = ((navigator.userAgentData && navigator.userAgentData.platform) || navigator.platform || '').toLowerCase();
    if (plat.includes('win') || ua.includes('windows')) os = 'windows';
    else if (plat.includes('mac') || ua.includes('mac os x') || ua.includes('macintosh')) os = 'darwin';
    else if (plat.includes('linux') || ua.includes('linux') || ua.includes('x11')) os = 'linux';

    if (navigator.userAgentData && navigator.userAgentData.getHighEntropyValues) {
      const hi = await navigator.userAgentData.getHighEntropyValues(['architecture']);
      const a = String(hi.architecture || '').toLowerCase();
      if (a.includes('arm')) arch = 'arm64';
      else if (a.includes('x86')) arch = 'amd64';
    } else if (ua.includes('arm64') || ua.includes('aarch64') || plat.includes('arm')) {
      arch = 'arm64';
    }
  } catch (_) {}
  return { os, arch };
}

async function checkNotifierUpdate() {
  if (!state.user) return;
  const bar = $('#updateBar');
  try {
    const { os, arch } = await detectBrowserPlatform();
    const dlUrl = `/download/notifier?os=${encodeURIComponent(os)}&arch=${encodeURIComponent(arch)}`;
    const dlBtn = $('#downloadClientBtn');
    if (dlBtn) dlBtn.href = dlUrl;
    const barDl = $('#updateBarDl');
    if (barDl) barDl.href = dlUrl;

    const d = await api.get(`/api/notifier/client-version?os=${encodeURIComponent(os)}&arch=${encodeURIComponent(arch)}`);
    const sv = $('#serverVer');
    if (sv && d.server) sv.textContent = String(d.server);
    if (dlBtn) {
      dlBtn.dataset.available = d.available === false ? '0' : '1';
      dlBtn.dataset.platform = d.detected_key || `${os}_${arch}`;
      dlBtn.dataset.releaseUrl = d.release_url || '';
    }
    if (!bar) return;
    const latest = String(d.latest || '');
    const client = String(d.client || '');
    const barText = $('#updateBarText');
    if (barText && latest) {
      barText.textContent = `检测到桌面提醒客户端有新版本 v${latest}（${d.detected_key || (os + '_' + arch)}）`;
    }
    if (client && semverLt(client, latest)
        && localStorage.getItem('notifierUpdateDismissed') !== latest) {
      bar.dataset.latest = latest;
      bar.classList.remove('is-hidden');
    } else {
      bar.classList.add('is-hidden');
    }
  } catch (_) { /* 未登录或网络错误时忽略 */ }
}

/* ---------------- 账号连接配置编辑 ---------------- */

async function saveAccountConfigFlow(id, btn) {
  const body = {
    password: ($('#cfgPwd-' + id)?.value || ''),
    username: ($('#cfgUser-' + id)?.value || '').trim(),
    imapHost: ($('#cfgImapHost-' + id)?.value || '').trim(),
    imapPort: parseInt($('#cfgImapPort-' + id)?.value || '993', 10) || 993,
    imapSecurity: $('#cfgImapSec-' + id)?.value || 'ssl',
    smtpHost: ($('#cfgSmtpHost-' + id)?.value || '').trim(),
    smtpPort: parseInt($('#cfgSmtpPort-' + id)?.value || '465', 10) || 465,
    smtpSecurity: $('#cfgSmtpSec-' + id)?.value || 'ssl',
  };
  btn.disabled = true;
  btn.textContent = '验证并保存中…';
  try {
    const updated = await api.put('/api/accounts/' + id + '/config', body, 35000);
    const idx = state.accounts.findIndex((a) => a.id === id);
    if (idx >= 0) state.accounts[idx] = { ...state.accounts[idx], ...updated };
    if (state.current && state.current.id === id) state.current = state.accounts[idx];
    if ($('#cfgPwd-' + id)) $('#cfgPwd-' + id).value = '';
    toast('连接配置已验证并保存', 'success');
    renderSettings();
    renderFolders();
  } catch (e) {
    toast('保存失败：' + e.message, 'error', 6000);
  } finally {
    btn.disabled = false;
    btn.textContent = '验证并保存连接配置';
  }
}

/* ---------------- 浏览器桌面通知与提示音 ---------------- */

function playNotifyBeep() {
  try {
    const Ctx = window.AudioContext || window.webkitAudioContext;
    if (!Ctx) return;
    const ctx = new Ctx();
    const osc = ctx.createOscillator();
    const gain = ctx.createGain();
    osc.type = 'sine';
    osc.frequency.setValueAtTime(880, ctx.currentTime);
    osc.frequency.exponentialRampToValueAtTime(660, ctx.currentTime + 0.14);
    gain.gain.setValueAtTime(0.08, ctx.currentTime);
    gain.gain.exponentialRampToValueAtTime(0.001, ctx.currentTime + 0.2);
    osc.connect(gain);
    gain.connect(ctx.destination);
    osc.start();
    osc.stop(ctx.currentTime + 0.21);
  } catch (_) {}
}

let lastWebNotifyAt = 0;
function notifyNewMailWeb(accountId, count) {
  const now = Date.now();
  if (now - lastWebNotifyAt < 5000) return;
  lastWebNotifyAt = now;
  if (state.webSound) playNotifyBeep();
  if (state.webNotify && typeof Notification !== 'undefined' && Notification.permission === 'granted') {
    const acc = state.accounts.find((a) => a.id === accountId);
    const label = acc ? (acc.remark || acc.email) : 'Varmail';
    try {
      const n = new Notification('收到新邮件 · ' + label, {
        body: `有 ${count} 封新邮件到达，点击查看`,
        icon: '/static/img/icon-256.png',
      });
      n.onclick = () => { window.focus(); n.close(); };
    } catch (_) {}
  }
}

/* ---------------- 可拖拽三栏宽度 ---------------- */

function initPaneSplitters() {
  const root = document.documentElement;
  try {
    const sw = parseInt(localStorage.getItem('varmail_sidebar_w') || '', 10);
    const lw = parseInt(localStorage.getItem('varmail_list_w') || '', 10);
    if (sw >= 180 && sw <= 420) root.style.setProperty('--sidebar-w', sw + 'px');
    if (lw > 0) root.style.setProperty('--list-w', Math.max(280, Math.min(560, lw)) + 'px');
  } catch (_) {}

  const bindSplit = (el, cssVar, min, max, key, startValFn) => {
    if (!el) return;
    el.addEventListener('pointerdown', (e) => {
      e.preventDefault();
      const startX = e.clientX;
      const startW = startValFn();
      el.classList.add('is-dragging');
      document.body.classList.add('is-resizing-pane');
      const onMove = (ev) => {
        const w = Math.max(min, Math.min(max, startW + (ev.clientX - startX)));
        root.style.setProperty(cssVar, w + 'px');
      };
      const onUp = () => {
        el.classList.remove('is-dragging');
        document.body.classList.remove('is-resizing-pane');
        const finalW = parseInt(getComputedStyle(root).getPropertyValue(cssVar), 10);
        if (finalW) { try { localStorage.setItem(key, String(finalW)); } catch (_) {} }
        window.removeEventListener('pointermove', onMove);
        window.removeEventListener('pointerup', onUp);
      };
      window.addEventListener('pointermove', onMove);
      window.addEventListener('pointerup', onUp);
    });
  };

  bindSplit($('#splitSidebar'), '--sidebar-w', 180, 420, 'varmail_sidebar_w',
    () => ($('.sidebar')?.getBoundingClientRect().width) || 242);
  bindSplit($('#splitList'), '--list-w', 280, 560, 'varmail_list_w',
    () => ($('.mail-list')?.getBoundingClientRect().width) || 336);
}

/* ---------------- 新增交互事件统一绑定 ---------------- */

function bindExtraEvents() {
  // 初始化列表密度 & 会话按钮状态 & 分栏宽度
  document.body.classList.toggle('density-compact', state.density === 'compact');
  if ($('#threadToggleBtn')) $('#threadToggleBtn').classList.toggle('is-active', state.threadMode);
  initPaneSplitters();

  // 列表快捷筛选胶囊
  $('#filterPills')?.addEventListener('click', (e) => {
    const pill = e.target.closest('.filter-pill[data-filter]');
    if (!pill) return;
    state.listFilter = pill.dataset.filter || '';
    for (const p of $('#filterPills').querySelectorAll('.filter-pill')) {
      p.classList.toggle('is-active', p === pill);
    }
    loadView(true);
  });

  // 会话视图切换
  $('#threadToggleBtn')?.addEventListener('click', () => {
    state.threadMode = !state.threadMode;
    $('#threadToggleBtn').classList.toggle('is-active', state.threadMode);
    try { localStorage.setItem('varmail_thread_mode', state.threadMode ? '1' : '0'); } catch (_) {}
    loadView(true);
    const k = parseOpenKey();
    if (k) openMessage(k.mb, k.uid, k.acc);
  });

  // 清空垃圾箱/回收站按钮
  $('#emptyFolderBtn')?.addEventListener('click', () => {
    if (state.current && state.view.type === 'folder') {
      emptyFolderFlow(state.current.id, state.view.mailbox);
    }
  });

  // 写信窗口拖拽上传附件
  const cWin = document.querySelector('#composeModal .compose-window');
  const dropMask = $('#composeDropMask');
  if (cWin && dropMask) {
    let dragDepth = 0;
    cWin.addEventListener('dragenter', (e) => {
      if (!e.dataTransfer || !e.dataTransfer.types || !Array.from(e.dataTransfer.types).includes('Files')) return;
      e.preventDefault();
      dragDepth++;
      dropMask.classList.remove('is-hidden');
    });
    cWin.addEventListener('dragover', (e) => {
      if (!e.dataTransfer || !e.dataTransfer.types || !Array.from(e.dataTransfer.types).includes('Files')) return;
      e.preventDefault();
    });
    cWin.addEventListener('dragleave', () => {
      dragDepth = Math.max(0, dragDepth - 1);
      if (dragDepth === 0) dropMask.classList.add('is-hidden');
    });
    cWin.addEventListener('drop', (e) => {
      if (!e.dataTransfer || !e.dataTransfer.files || !e.dataTransfer.files.length) return;
      e.preventDefault();
      dragDepth = 0;
      dropMask.classList.add('is-hidden');
      for (const f of e.dataTransfer.files) state.composeFiles.push(f);
      state.composeDirty = true;
      renderComposeAtts();
      toast(`已添加 ${e.dataTransfer.files.length} 个附件`, 'success');
    });
  }

  // 附件预览弹窗 / 原文查看弹窗 / 快捷键弹窗关闭
  const closePreview = () => {
    $('#previewModal').classList.add('is-hidden');
    $('#previewBody').innerHTML = '';
    $('#previewBody').classList.remove('is-image');
    $('#previewZoomBar')?.classList.add('is-hidden');
    resetPreviewZoom();
  };
  $('#previewClose')?.addEventListener('click', closePreview);
  $('#previewModal')?.addEventListener('mousedown', (e) => { if (e.target === $('#previewModal')) closePreview(); });

  // 图片预览缩放：按钮、滚轮、双击、拖拽平移
  $('#pzInBtn')?.addEventListener('click', () => setPreviewScale(previewZoom.scale + 0.25));
  $('#pzOutBtn')?.addEventListener('click', () => setPreviewScale(previewZoom.scale - 0.25));
  $('#pzResetBtn')?.addEventListener('click', resetPreviewZoom);

  const pBody = $('#previewBody');
  pBody?.addEventListener('wheel', (e) => {
    if (!pBody.classList.contains('is-image') || !pBody.querySelector('img')) return;
    e.preventDefault();
    const step = e.deltaY < 0 ? 0.2 : -0.2;
    setPreviewScale(previewZoom.scale + step);
  }, { passive: false });

  pBody?.addEventListener('dblclick', (e) => {
    if (!e.target.closest('img')) return;
    if (previewZoom.scale > 1.01) resetPreviewZoom();
    else setPreviewScale(2);
  });

  pBody?.addEventListener('mousedown', (e) => {
    const img = e.target.closest('img');
    if (!img || previewZoom.scale <= 1.001 || e.button !== 0) return;
    e.preventDefault();
    previewZoom.dragging = true;
    previewZoom.startX = e.clientX;
    previewZoom.startY = e.clientY;
    previewZoom.baseTx = previewZoom.tx;
    previewZoom.baseTy = previewZoom.ty;
    img.classList.add('is-dragging');
  });

  window.addEventListener('mousemove', (e) => {
    if (!previewZoom.dragging) return;
    previewZoom.tx = previewZoom.baseTx + (e.clientX - previewZoom.startX);
    previewZoom.ty = previewZoom.baseTy + (e.clientY - previewZoom.startY);
    applyPreviewZoom();
  });

  window.addEventListener('mouseup', () => {
    if (!previewZoom.dragging) return;
    previewZoom.dragging = false;
    $('#previewBody img')?.classList.remove('is-dragging');
  });

  const closeRaw = () => { $('#rawModal').classList.add('is-hidden'); };
  $('#rawClose')?.addEventListener('click', closeRaw);
  $('#rawModal')?.addEventListener('mousedown', (e) => { if (e.target === $('#rawModal')) closeRaw(); });
  $('#rawCopyBtn')?.addEventListener('click', () => {
    const txt = $('#rawPre')?.textContent || '';
    navigator.clipboard?.writeText(txt).then(() => toast('已复制原文到剪贴板', 'success')).catch(() => toast('复制失败', 'error'));
  });

  const openShortcuts = () => $('#shortcutsModal')?.classList.remove('is-hidden');
  const closeShortcuts = () => $('#shortcutsModal')?.classList.add('is-hidden');
  $('#shortcutsBtn')?.addEventListener('click', openShortcuts);
  $('#shortcutsClose')?.addEventListener('click', closeShortcuts);
  $('#shortcutsDone')?.addEventListener('click', closeShortcuts);
  $('#shortcutsModal')?.addEventListener('mousedown', (e) => { if (e.target === $('#shortcutsModal')) closeShortcuts(); });

  // 点击阅读区外部关闭「更多」菜单
  document.addEventListener('click', (e) => {
    const mm = $('#readingMoreMenu');
    if (mm && !mm.classList.contains('is-hidden') && !e.target.closest('.reading-more-wrap')) {
      mm.classList.add('is-hidden');
    }
  });

  // 全局快捷键 + 写信 Ctrl+Enter 发送
  document.addEventListener('keydown', (e) => {
    // 写信窗口 Ctrl+Enter 快速发送
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && !$('#composeModal').classList.contains('is-hidden')) {
      e.preventDefault();
      submitSend();
      return;
    }
    if (e.key === 'Escape') {
      closePreview();
      closeRaw();
      closeShortcuts();
      return;
    }
    // 正在输入框/富文本编辑器或弹窗打开时不触发单键快捷键
    const tag = (e.target && e.target.tagName) || '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (e.target && e.target.isContentEditable)) return;
    if (e.ctrlKey || e.metaKey || e.altKey) return;
    if (!state.user || state.mode === 'contacts') return;
    const anyModal = !$('#composeModal').classList.contains('is-hidden') ||
      !$('#settingsModal').classList.contains('is-hidden') ||
      !$('#previewModal').classList.contains('is-hidden') ||
      !$('#rawModal').classList.contains('is-hidden');
    if (anyModal) return;

    if (e.key === '?') { e.preventDefault(); openShortcuts(); }
    else if (e.key === 'c') { e.preventDefault(); openCompose('new'); }
    else if (e.key === '/') { e.preventDefault(); $('#searchBtn').click(); }
    else if (e.key === 'j' || e.key === 'ArrowDown') { e.preventDefault(); navigateMessage(1); }
    else if (e.key === 'k' || e.key === 'ArrowUp') { e.preventDefault(); navigateMessage(-1); }
    else if (e.key === 'r' && state.openKey) { e.preventDefault(); readingAct('reply'); }
    else if (e.key === 'a' && state.openKey) { e.preventDefault(); readingAct('replyAll'); }
    else if (e.key === 'f' && state.openKey) { e.preventDefault(); readingAct('forward'); }
    else if (e.key === 'u' && state.openKey) { e.preventDefault(); readingAct('unread'); }
    else if (e.key === 'Delete' && state.openKey) { e.preventDefault(); readingAct('delete'); }
    else if (e.key === 's' && state.openKey) {
      e.preventDefault();
      const k = parseOpenKey();
      if (k) {
        const cached = state.messages.find((x) => (x.accountId || state.current.id) === k.acc && x.mailbox === k.mb && x.uid === k.uid);
        toggleStar(k.mb, k.uid, cached ? cached.flagged : false);
      }
    }
  });
}

/* ---------------- 启动 ---------------- */

(async function boot() {
  bindEvents();
  try {
    window.__presets = await api.get('/api/presets');
  } catch (_) {
    window.__presets = [];
  }
  // 检查登录会话
  try {
    state.user = await api.get('/api/auth/me');
  } catch (_) {
    state.user = null;
  }
  if (!state.user) {
    showAuth();
    return;
  }
  await init();
})();
