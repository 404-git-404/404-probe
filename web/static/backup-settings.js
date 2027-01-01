(() => {
  'use strict';

  const charset = 'qpzry9x8gf2tvdw0s3jn54khce6mua7l';
  const generators = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3];

  // age's X25519 keys use Bech32 with the original checksum constant.
  function encode(hrp, bytes) {
    const words = [];
    let buffer = 0, bits = 0;
    for (const byte of bytes) {
      buffer = (buffer << 8) | byte;
      bits += 8;
      while (bits >= 5) {
        bits -= 5;
        words.push((buffer >>> bits) & 31);
      }
    }
    if (bits) words.push((buffer << (5 - bits)) & 31);
    const chars = Array.from(hrp, ch => ch.charCodeAt(0));
    let check = 1;
    for (const word of [...chars.map(c => c >>> 5), 0, ...chars.map(c => c & 31), ...words, 0, 0, 0, 0, 0, 0]) {
      const top = check >>> 25;
      check = ((check & 0x1ffffff) << 5) ^ word;
      for (let i = 0; i < generators.length; i++) {
        if ((top >>> i) & 1) check ^= generators[i];
      }
    }
    check ^= 1;
    for (let i = 5; i >= 0; i--) words.push((check >>> (i * 5)) & 31);
    return `${hrp}1${words.map(word => charset[word]).join('')}`;
  }

  async function generateAgeKey() {
    const pair = await crypto.subtle.generateKey({name: 'X25519'}, true, ['deriveBits']);
    const jwk = await crypto.subtle.exportKey('jwk', pair.privateKey);
    const bytes = value => Uint8Array.from(atob(value.replace(/-/g, '+').replace(/_/g, '/')), ch => ch.charCodeAt(0));
    return {recipient: encode('age', bytes(jwk.x)), identity: encode('age-secret-key-', bytes(jwk.d)).toUpperCase()};
  }

  function translateBackupReasonLine(line) {
    const text = String(line || '').trim();
    if (!text) return '';
    if (text === 'could not create backup working directory') return '无法创建备份工作目录';
    if (text === 'could not remove backup working files') return '无法清理备份临时文件';
    if (text === 'upload backup: could not reopen encrypted backup working file') return '上传失败：无法读取加密文件';
    if (text.startsWith('prepare backup: ')) return '打包失败：' + text.slice('prepare backup: '.length);
    if (text.startsWith('upload backup: ')) return '上传失败：' + text.slice('upload backup: '.length);
    if (text.startsWith('apply R2 retention: ')) return '清理旧备份失败：' + text.slice('apply R2 retention: '.length);
    return text;
  }

  function translateBackupReason(reason) {
    if (!reason) return '';
    return String(reason).split(/\r?\n/).map(translateBackupReasonLine).filter(Boolean).join('；');
  }

  let restoreAccepted = false;

  function formatRestoreTime(ms) {
    if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '—';
    const d = new Date(ms);
    if (!Number.isFinite(d.getTime())) return '—';
    const pad = n => String(n).padStart(2, '0');
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function formatRestoreSizeMB(size) {
    const n = Number(size);
    if (!Number.isFinite(n) || n < 0) return '—';
    return `${(n / 1e6).toFixed(1)} MB`;
  }

  function translateRestoreObjectsError(code, message) {
    if (code === 'r2_not_configured') return '先在上面填好 R2 信息并保存';
    if (code === 'r2_error') return message ? `读取失败：${message}` : '读取失败';
    return message || '读取备份列表失败，请稍后重试。';
  }

  function translateRestoreSubmitError(code, message) {
    switch (code) {
      case 'password_required': return '密码确认已过期，请再输一次密码。';
      case 'invalid_private_key': return '私钥格式不对';
      case 'object_not_found': return '这份备份不存在';
      case 'restore_running': return '已有恢复在进行';
      case 'restore_unsupported': return '这台 Server 不支持面板恢复，请用命令行 database restore-backup';
      case 'upgrade_pending': return '有未完成的 Server 升级';
      case 'low_space': return '磁盘空间不足';
      case 'r2_not_configured': return '先在上面填好 R2 信息并保存';
      case 'r2_error': return message ? `读取失败：${message}` : '读取失败';
      default: return message || '恢复请求失败，请重试。';
    }
  }

  function translateRestoreFailedError(code, message) {
    switch (code) {
      case 'decrypt_failed': return '解密失败，私钥可能不对';
      case 'verify_failed': return '备份校验失败';
      case 'schema_too_new': return '备份来自更新的版本，请先升级 Server';
      case 'download_failed': return message ? `下载失败：${message}` : '下载失败';
      case 'timeout': return '超时';
      case 'helper_timeout': return '恢复没有开始，请在 Server 上检查恢复服务';
      case 'helper_failed': return '恢复失败，已回滚';
      case 'rollback_failed': return message ? `恢复和回滚都失败，原数据在：${message}` : '恢复和回滚都失败';
      default: return message ? `恢复失败：${message}` : '恢复失败';
    }
  }

  function loginURL() {
    return restoreAccepted ? '/login?restored=1' : '/login';
  }

  function attach({request, session, page, backupAvailable, remembered = () => false, csrfToken}) {
    const path = '/api/v1/web/settings/backup';
    const restoreBase = '/api/v1/web/backup';
    const get = id => document.getElementById(id);
    const field = key => get(`backup-${key}`);
    const fields = field('fields'), form = field('form'), enabled = field('enabled');
    const restoreListBtn = get('backup-restore-list-btn');
    const restoreListMsg = get('backup-restore-list-msg');
    const restoreListEl = get('backup-restore-list');
    const restoreKeyInput = get('backup-restore-key');
    const restoreSubmitBtn = get('backup-restore-submit');
    const passwordDialog = get('backup-restore-password-dialog');
    const passwordForm = get('backup-restore-password-form');
    const passwordInput = get('backup-restore-password');
    const passwordError = get('backup-restore-password-error');
    const passwordSubmit = get('backup-restore-password-submit');
    const passwordCancel = get('backup-restore-password-cancel');
    let passwordCheck;
    const restoreProgressBox = get('backup-restore-progress');
    const restoreStatusEl = get('backup-restore-status');
    const restoreBarTrack = get('backup-restore-bar-track');
    const restoreBarFill = get('backup-restore-bar-fill');
    const formatTime = new Intl.DateTimeFormat('zh-CN', {dateStyle: 'medium', timeStyle: 'short'});
    const formatSize = new Intl.NumberFormat('zh-CN', {maximumFractionDigits: 1});
    let state, draftKey, available = backupAvailable(), busy = false, dirty = false, reading = false;
    let operation = 0, formRevision = 0;
    let restoreObjects = [], selectedRestoreObject = '';
    let restoreListing = false, restoreSubmitting = false, restoreActive = false;
    let restorePollTimer = null, restorePollController = null, restorePollSeq = 0;
    const localTime = at => at ? formatTime.format(new Date(at)) : '—';
    const sizeText = size => size >= 1048576 ? `${formatSize.format(size / 1048576)} MiB`
      : size >= 1024 ? `${formatSize.format(size / 1024)} KiB` : `${size} B`;

    function result(message = '', error = false) {
      field('result').textContent = message;
      field('result').classList.toggle('settings-error', error);
    }
    function clearKey() {
      draftKey = undefined;
      field('private').textContent = '';
      field('key-saved').checked = false;
      field('key').hidden = true;
    }
    function clearCredentials() {
      field('access').value = '';
      field('secret').value = '';
    }
    function isRestoreLocked() {
      return restoreActive || restoreSubmitting;
    }
    function canStartRestore() {
      return Boolean(selectedRestoreObject && restoreKeyInput && restoreKeyInput.value.trim() && !restoreListing && !isRestoreLocked());
    }
    function syncRestoreControls() {
      const locked = isRestoreLocked();
      if (restoreListBtn) restoreListBtn.disabled = restoreListing || locked;
      if (restoreKeyInput) restoreKeyInput.disabled = locked;
      if (restoreListEl) {
        for (const radio of restoreListEl.querySelectorAll('input[type="radio"]')) {
          radio.disabled = restoreListing || locked;
        }
      }
      if (restoreSubmitBtn && !restoreConfirm?.isRunning()) {
        restoreSubmitBtn.disabled = !canStartRestore();
      }
    }
    function controls() {
      const locked = isRestoreLocked();
      fields.disabled = !state || busy || state.running || locked;
      field('save').disabled = !dirty || Boolean(draftKey && !field('key-saved').checked) || locked;
      field('run').disabled = !state?.enabled || Boolean(state?.running) || busy || dirty || locked;
      field('run').textContent = state?.running ? '备份中…' : '立即备份';
      field('rekey').hidden = !state?.recipient_saved || Boolean(draftKey);
      syncRestoreControls();
    }
    function clearRestoreKey() {
      if (restoreKeyInput) restoreKeyInput.value = '';
      restoreConfirm?.reset('恢复');
      syncRestoreControls();
    }
    function setRestoreListMessage(message = '', error = false) {
      if (!restoreListMsg) return;
      restoreListMsg.textContent = message;
      restoreListMsg.hidden = !message;
      restoreListMsg.classList.toggle('settings-error', error);
    }
    function setRestoreProgress({text = '', error = false, percent = null, stateName = ''} = {}) {
      if (!restoreProgressBox || !restoreStatusEl) return;
      if (!text) {
        restoreProgressBox.hidden = true;
        delete restoreProgressBox.dataset.restoreState;
        restoreStatusEl.textContent = '';
        restoreStatusEl.classList.remove('settings-error');
        if (restoreBarTrack) restoreBarTrack.hidden = true;
        if (restoreBarFill) restoreBarFill.style.width = '0%';
        return;
      }
      restoreProgressBox.hidden = false;
      if (stateName) restoreProgressBox.dataset.restoreState = stateName;
      else delete restoreProgressBox.dataset.restoreState;
      restoreStatusEl.textContent = text;
      restoreStatusEl.classList.toggle('settings-error', error);
      if (restoreBarTrack && restoreBarFill) {
        const showBar = typeof percent === 'number' && Number.isFinite(percent);
        restoreBarTrack.hidden = !showBar;
        restoreBarFill.style.width = showBar ? `${Math.min(100, Math.max(0, percent))}%` : '0%';
      }
    }
    function renderRestoreObjects() {
      if (!restoreListEl) return;
      if (!restoreObjects.length) {
        restoreListEl.hidden = true;
        restoreListEl.replaceChildren();
        selectedRestoreObject = '';
        syncRestoreControls();
        return;
      }
      if (!restoreObjects.some(o => o.name === selectedRestoreObject)) {
        selectedRestoreObject = '';
      }
      const rows = restoreObjects.map(obj => {
        const label = document.createElement('label');
        label.className = 'backup-restore-row';
        label.title = obj.name || '';
        const radio = document.createElement('input');
        radio.type = 'radio';
        radio.name = 'backup-restore-object';
        radio.value = obj.name || '';
        radio.checked = obj.name === selectedRestoreObject;
        radio.addEventListener('change', () => {
          if (!radio.checked) return;
          selectedRestoreObject = obj.name || '';
          if (restoreConfirm?.isArmed()) restoreConfirm.reset('恢复');
          syncRestoreControls();
        });
        const timeSpan = document.createElement('span');
        timeSpan.className = 'backup-restore-time';
        timeSpan.textContent = formatRestoreTime(obj.last_modified);
        const sizeSpan = document.createElement('span');
        sizeSpan.className = 'backup-restore-size';
        sizeSpan.textContent = formatRestoreSizeMB(obj.size);
        label.append(radio, timeSpan, sizeSpan);
        return label;
      });
      restoreListEl.replaceChildren(...rows);
      restoreListEl.hidden = false;
      syncRestoreControls();
    }
    function stopRestorePoll() {
      restorePollSeq++;
      restorePollController?.abort();
      restorePollController = null;
      if (restorePollTimer != null) {
        clearTimeout(restorePollTimer);
        restorePollTimer = null;
      }
    }
    function scheduleRestorePoll(seq) {
      if (seq !== restorePollSeq || document.hidden || page() !== 'backup') return;
      if (restorePollTimer != null) clearTimeout(restorePollTimer);
      restorePollTimer = setTimeout(() => {
        restorePollTimer = null;
        if (seq === restorePollSeq && !document.hidden && page() === 'backup') {
          void pollRestoreStatus({initial: false, seq});
        }
      }, 2000);
    }
    async function pollRestoreStatus({initial = false, seq = null} = {}) {
      if (document.hidden || page() !== 'backup') return;
      if (seq == null) {
        stopRestorePoll();
        seq = restorePollSeq;
      }
      if (seq !== restorePollSeq) return;
      const controller = new AbortController();
      restorePollController = controller;
      try {
        const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]);
        const response = await fetch(`${restoreBase}/restore/status`, {cache: 'no-store', signal});
        if (seq !== restorePollSeq) return;
        if (response.status === 401) {
          stopRestorePoll();
          location.assign(loginURL());
          return;
        }
        if (response.status >= 500) {
          const errBody = await response.json().catch(() => ({}));
          if (seq !== restorePollSeq) return;
          const errCode = errBody?.error?.code || errBody?.code || '';
          if (restoreActive || errCode === 'restore_running') {
            restoreActive = true;
            setRestoreProgress({text: '正在重启…', stateName: 'restarting'});
            controls();
            scheduleRestorePoll(seq);
          }
          return;
        }
        if (!response.ok) return;
        const status = await response.json().catch(() => ({}));
        if (seq !== restorePollSeq) return;
        const st = status?.state || 'idle';
        if (st === 'downloading') {
          restoreActive = true;
          const total = Number(status.total_bytes) || 0;
          const downloaded = Math.max(0, Number(status.downloaded_bytes) || 0);
          const pct = total > 0 ? Math.min(100, Math.max(0, Math.round((downloaded / total) * 100))) : 0;
          setRestoreProgress({text: `下载中 ${pct}%`, percent: pct, stateName: 'downloading'});
          controls();
          scheduleRestorePoll(seq);
          return;
        }
        if (st === 'verifying') {
          restoreActive = true;
          setRestoreProgress({text: '校验中…', stateName: 'verifying'});
          controls();
          scheduleRestorePoll(seq);
          return;
        }
        if (st === 'restoring') {
          restoreActive = true;
          restoreAccepted = true; // a reloaded page that sees the restore running counts as well
          setRestoreProgress({text: '恢复中，Server 即将重启…', stateName: 'restoring'});
          controls();
          scheduleRestorePoll(seq);
          return;
        }
        if (st === 'failed') {
          restoreActive = false;
          restoreAccepted = false;
          stopRestorePoll();
          setRestoreProgress({
            text: translateRestoreFailedError(status.error_code, status.message),
            error: true,
            stateName: 'failed',
          });
          controls();
          return;
        }
        if (st === 'succeeded') {
          restoreActive = false;
          stopRestorePoll();
          setRestoreProgress({text: '恢复完成', stateName: 'succeeded'});
          controls();
          return;
        }
        // idle
        restoreActive = false;
        stopRestorePoll();
        if (!initial) setRestoreProgress({});
        controls();
      } catch {
        if (seq !== restorePollSeq) return;
        if (restoreActive) {
          setRestoreProgress({text: '正在重启…', stateName: 'restarting'});
          controls();
          scheduleRestorePoll(seq);
        }
      } finally {
        if (restorePollController === controller) restorePollController = null;
      }
    }
    async function listRestoreObjects() {
      if (restoreListing || isRestoreLocked()) return;
      restoreListing = true;
      setRestoreListMessage('正在读取备份列表…', false);
      syncRestoreControls();
      try {
        const view = await request(`${restoreBase}/objects`, 'GET', undefined, 15000);
        const list = Array.isArray(view?.objects) ? view.objects : [];
        restoreObjects = list;
        if (!list.length) {
          setRestoreListMessage('没有备份', false);
          renderRestoreObjects();
        } else {
          setRestoreListMessage('', false);
          renderRestoreObjects();
        }
      } catch (error) {
        restoreObjects = [];
        renderRestoreObjects();
        setRestoreListMessage(translateRestoreObjectsError(error.details?.code, error.details?.message), true);
      } finally {
        restoreListing = false;
        syncRestoreControls();
      }
    }
    async function requestRestore() {
      if (!remembered()) return submitRestore();
      if (!canStartRestore() || !passwordDialog) return;
      clearPasswordDialog();
      const object = restoreObjects.find(item => item.name === selectedRestoreObject);
      const stamp = formatRestoreTime(object?.last_modified);
      const label = stamp === '—' ? selectedRestoreObject : stamp.replace(/^\d{4}-(\d{2})-(\d{2})/, (_, month, day) => `${Number(month)} 月 ${Number(day)} 日`);
      const description = get('backup-restore-password-description');
      description.textContent = `恢复 ${label} 的备份`;
      description.title = selectedRestoreObject;
      passwordDialog.showModal();
      passwordCancel.focus({preventScroll: true});
    }
    function clearPasswordDialog() {
      passwordCheck?.abort();
      passwordCheck = undefined;
      passwordInput.value = '';
      passwordError.textContent = '';
      passwordError.hidden = true;
      passwordSubmit.disabled = false;
    }
    passwordForm?.addEventListener('submit', async event => {
      event.preventDefault();
      if (passwordCheck || !canStartRestore()) return;
      const controller = new AbortController();
      passwordCheck = controller;
      passwordSubmit.disabled = true;
      passwordError.hidden = true;
      let token;
      try {
        await session();
        if (controller.signal.aborted) return;
        token = await globalThis.DialogShell.confirmPassword(passwordInput.value, csrfToken(), controller.signal);
      } catch (error) {
        if (!controller.signal.aborted) {
          passwordError.textContent = error.message;
          passwordError.hidden = false;
        }
        return;
      } finally {
        if (passwordCheck === controller) {
          passwordCheck = undefined;
          passwordInput.value = '';
          passwordSubmit.disabled = false;
        }
      }
      if (controller.signal.aborted || !passwordDialog.open) return;
      passwordDialog.close();
      await submitRestore(token);
    });
    passwordCancel?.addEventListener('click', () => {
      clearPasswordDialog();
      passwordDialog.close();
    });
    passwordDialog?.addEventListener('cancel', clearPasswordDialog);
    passwordDialog?.addEventListener('close', () => {
      if (!passwordDialog.open) clearPasswordDialog();
    });
    async function submitRestore(confirmToken) {
      if (!canStartRestore()) return;
      const objectName = selectedRestoreObject;
      const privateKey = restoreKeyInput.value.trim();
      restoreKeyInput.value = '';
      restoreSubmitting = true;
      setRestoreProgress({text: '正在提交恢复请求…', stateName: 'submitting'});
      controls();
      try {
        await session();
        await request(`${restoreBase}/restore`, 'POST', {object: objectName, private_key: privateKey}, 30000, confirmToken);
        restoreSubmitting = false;
        restoreActive = true;
        restoreAccepted = true;
        controls();
        void pollRestoreStatus({initial: false});
      } catch (error) {
        restoreSubmitting = false;
        const code = error.details?.code || '';
        const msg = translateRestoreSubmitError(code, error.details?.message);
        setRestoreProgress({text: msg, error: true, stateName: 'error'});
        controls();
        if (code === 'restore_running') {
          void pollRestoreStatus({initial: true});
        }
      }
    }
    const restoreConfirm = restoreSubmitBtn && globalThis.DialogShell?.doubleConfirm
      ? globalThis.DialogShell.doubleConfirm(restoreSubmitBtn, {
        dialog: null,
        label: '恢复',
        canConfirm: canStartRestore,
        onConfirm: requestRestore,
        needsSecondClick: () => !remembered(),
      })
      : null;
    restoreListBtn?.addEventListener('click', () => { void listRestoreObjects(); });
    restoreKeyInput?.addEventListener('input', () => {
      if (restoreConfirm?.isArmed()) restoreConfirm.reset('恢复');
      syncRestoreControls();
    });
    function render(view) {
      const finished = state?.running && !view.running;
      state = view;
      get('panel-backup-failure').hidden = !view.alert;
      if (page() !== 'backup') return;
      if (!dirty && !busy) {
        formRevision = view.revision;
        enabled.checked = view.enabled;
        field('endpoint').value = view.endpoint || '';
        field('bucket').value = view.bucket || '';
        field('prefix').value = view.prefix || '';
        field('keep').value = view.keep;
        field('time').value = view.daily_at;
      }
      field('credential-note').hidden = !view.credentials_saved;
      field('key-note').hidden = !view.recipient_saved;
      field('success').textContent = view.last_success ? `${localTime(view.last_success)} · ${sizeText(view.last_size)}` : '—';
      field('last-failure').textContent = view.last_failure ? `${localTime(view.last_failure)} · ${translateBackupReason(view.reason)}` : '—';
      field('last-failure').classList.toggle('settings-error', Boolean(view.last_failure));
      field('next').textContent = view.next ? `${localTime(view.next)}（浏览器本地时间）` : '—';
      field('count').textContent = view.object_count ?? '—';
      field('overdue').hidden = !view.overdue;
      if (finished) result();
      controls();
    }
    async function refresh() {
      if (reading || busy || isRestoreLocked()) return;
      reading = true;
      const expected = operation;
      try {
        const view = await request(path);
        if (expected === operation) render(view);
      } catch {
        if (!state && page() === 'backup') result('读取备份设置失败。', true);
      } finally {
        reading = false;
      }
    }
    function destination() {
      return {endpoint: field('endpoint').value.trim(), bucket: field('bucket').value, prefix: field('prefix').value,
        access_key_id: field('access').value, secret_access_key: field('secret').value};
    }
    async function mutate(action, method, data, message) {
      if (busy || isRestoreLocked()) return;
      busy = true;
      const expected = ++operation;
      controls();
      result();
      try {
        await session();
        const view = await request(path + action, method, data, 15000);
        if (method === 'PUT' && expected === operation) {
          dirty = false;
          clearKey();
          clearCredentials();
        }
        busy = false;
        if (method === 'PUT' || action === '/run') render(view);
        if (expected === operation) result(message);
      } catch (error) {
        if (expected === operation) result(error.details?.message || '操作失败，请刷新后重试。', true);
      } finally {
        busy = false;
        controls();
      }
    }
    async function generate() {
      if (busy || draftKey || isRestoreLocked()) return;
      busy = true;
      const expected = ++operation;
      controls();
      try {
        const key = await generateAgeKey();
        if (expected !== operation) return;
        draftKey = key;
        dirty = true;
        field('private').textContent = key.identity;
        field('key').hidden = false;
        field('download').disabled = false;
      } catch {
        if (expected !== operation) return;
        if (!state?.recipient_saved) enabled.checked = false;
        result('浏览器无法生成 age 钥匙。请使用支持 Web Crypto X25519 的浏览器。', true);
      } finally {
        busy = false;
        controls();
      }
    }

    form.addEventListener('input', () => { dirty = true; controls(); });
    enabled.addEventListener('change', () => {
      if (enabled.checked && !state?.recipient_saved) void generate();
    });
    field('rekey').addEventListener('click', generate);
    field('cancel-key').addEventListener('click', () => {
      clearKey();
      if (!state.recipient_saved) enabled.checked = false;
      controls();
    });
    field('download').addEventListener('click', () => {
      if (!draftKey) return;
      const url = URL.createObjectURL(new Blob([`${draftKey.identity}\n`], {type: 'text/plain'}));
      const link = document.createElement('a');
      link.href = url;
      link.download = '404-probe-backup.agekey';
      link.click();
      field('download').disabled = true;
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    });
    form.addEventListener('submit', event => {
      event.preventDefault();
      if (!state || field('save').disabled) return;
      void mutate('', 'PUT', {...destination(), enabled: enabled.checked, keep: field('keep').valueAsNumber,
        daily_at: field('time').value, revision: formRevision, recipient: draftKey?.recipient || '', key_saved: field('key-saved').checked}, '已保存。');
    });
    field('test').addEventListener('click', () => void mutate('/test', 'POST', destination(), '连接成功'));
    field('run').addEventListener('click', () => void mutate('/run', 'POST', {}, '已开始备份。'));
    let refreshTimer, refreshInterval;
    function scheduleRefresh() {
      const nextInterval = page() === 'backup' ? 5000 : 60000;
      if (refreshInterval === nextInterval) return;
      refreshInterval = nextInterval;
      clearInterval(refreshTimer);
      refreshTimer = setInterval(() => {
        if (!document.hidden && !isRestoreLocked() && (available || page() === 'backup')) void refresh();
      }, refreshInterval);
    }
    document.addEventListener('dashboard:page', event => {
      scheduleRefresh();
      if (event.detail === 'backup') {
        if (state) render(state);
        void refresh();
        void pollRestoreStatus({initial: true});
      } else {
        operation++;
        dirty = false;
        clearKey();
        clearCredentials();
        clearRestoreKey();
        stopRestorePoll();
        result();
      }
    });
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) stopRestorePoll();
      else if (page() === 'backup') void pollRestoreStatus({initial: !restoreActive});
    });
    document.addEventListener('dashboard:backup-available', () => {
      if (!available) {
        available = true;
        void refresh();
      }
    });
    globalThis.PanelAssets?.protect(() => dirty || busy || Boolean(draftKey));
    scheduleRefresh();
    window.addEventListener('pagehide', () => { clearInterval(refreshTimer); operation++; clearKey(); clearCredentials(); clearRestoreKey(); stopRestorePoll(); });
    syncRestoreControls();
    if (available || page() === 'backup') void refresh();
    if (page() === 'backup') void pollRestoreStatus({initial: true});
  }

  const api = {
    attach,
    translateBackupReason,
    formatRestoreTime,
    formatRestoreSizeMB,
    translateRestoreObjectsError,
    translateRestoreSubmitError,
    translateRestoreFailedError,
    loginURL,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  globalThis.ProbeBackupSettings = api;
})();
