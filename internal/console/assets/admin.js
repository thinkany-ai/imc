// imc console runtime. Adapted from connany's admin.js (MIT): forms with
// data-api post JSON with the CSRF token; data-confirm asks first;
// data-reload / data-redirect / data-key-result decide what happens after.
(() => {
  'use strict';
  const csrf = document.querySelector('meta[name="csrf-token"]')?.content || '';
  const toast = document.querySelector('#toast');
  let toastTimer;
  function notify(message) {
    toast.textContent = message; toast.hidden = false;
    clearTimeout(toastTimer); toastTimer = setTimeout(() => { toast.hidden = true; }, 4500);
  }
  // A gateway in front of imc can answer with its own HTML page (e.g. on 502/504).
  async function readJson(response) {
    const text = await response.text();
    try { return JSON.parse(text); }
    catch { return { error: { message: `服务器返回了非预期的响应（HTTP ${response.status}），请稍后重试或查看服务日志。` } }; }
  }
  try { const notice = sessionStorage.getItem('imc_notice'); sessionStorage.removeItem('imc_notice'); if (notice) notify(notice); } catch {}
  document.querySelectorAll('[data-copy]').forEach(button => button.addEventListener('click', async () => {
    const input = document.getElementById(button.dataset.copy);
    try { await navigator.clipboard.writeText(input.value); notify('已复制'); }
    catch { input.focus(); input.select(); notify('已选中文本，请手动复制'); }
  }));

  // One dialog shows any secret once: API keys and webhook signing secrets.
  const keyDialog = document.querySelector('#key-dialog');
  const keyTitle = document.querySelector('#key-title');
  const keyNote = document.querySelector('#key-note');
  const issued = document.querySelector('#issued-key');
  function closeKey() { issued.value = ''; window.location.assign(keyDialog.dataset.return || location.pathname); }
  document.querySelector('#close-key')?.addEventListener('click', closeKey);
  keyDialog?.addEventListener('cancel', event => { event.preventDefault(); closeKey(); });
  // Never persist secrets in local/session storage.
  window.addEventListener('pagehide', () => { if (issued) issued.value = ''; });

  const accountMenu = document.querySelector('.account-menu');
  const closeAccountMenu = () => { if (accountMenu) accountMenu.open = false; };
  document.addEventListener('click', event => { if (accountMenu && !accountMenu.contains(event.target)) closeAccountMenu(); });
  document.addEventListener('keydown', event => {
    if (event.key === 'Escape' && accountMenu?.open) { closeAccountMenu(); accountMenu.querySelector('summary').focus(); }
  });
  accountMenu?.querySelector('[data-dialog]')?.addEventListener('click', closeAccountMenu);
  const settingsDialog = document.querySelector('#account-settings');
  const settingsTabs = [...document.querySelectorAll('[data-settings-tab]')];
  function selectSettingsTab(tab) {
    settingsTabs.forEach(button => {
      const selected = button === tab;
      button.setAttribute('aria-selected', String(selected)); button.tabIndex = selected ? 0 : -1;
      document.getElementById(button.getAttribute('aria-controls')).hidden = !selected;
    });
  }
  settingsTabs.forEach((tab, index) => {
    tab.addEventListener('click', () => selectSettingsTab(tab));
    tab.addEventListener('keydown', event => {
      const direction = ['ArrowDown','ArrowRight'].includes(event.key) ? 1 : ['ArrowUp','ArrowLeft'].includes(event.key) ? -1 : 0;
      if (!direction && !['Home','End'].includes(event.key)) return;
      event.preventDefault();
      const next = settingsTabs[event.key === 'Home' ? 0 : event.key === 'End' ? settingsTabs.length-1 : (index+direction+settingsTabs.length)%settingsTabs.length];
      selectSettingsTab(next); next.focus();
    });
  });
  settingsDialog?.addEventListener('close', () => {
    settingsDialog.querySelector('form')?.reset();
    const error = settingsDialog.querySelector('.form-error'); if (error) error.hidden = true;
    accountMenu?.querySelector('summary').focus();
  });
  // Opening settings from "change password" lands on the account tab.
  document.querySelectorAll('[data-dialog="account-settings"]').forEach(button => button.addEventListener('click', () => {
    if (!button.closest('.account-menu')) { const tab = document.querySelector('#settings-tab-account'); if (tab) selectSettingsTab(tab); }
  }));

  // Generic dialogs: [data-dialog] opens by id, [data-close] closes, a matching #hash opens on load.
  document.querySelectorAll('[data-dialog]').forEach(button => button.addEventListener('click', () => {
    const target = document.getElementById(button.dataset.dialog);
    if (!target) return;
    history.replaceState(null, '', `#${target.id}`);
    target.showModal();
  }));
  document.querySelectorAll('dialog').forEach(item => {
    item.querySelectorAll('[data-close]').forEach(button => button.addEventListener('click', () => item.close()));
    item.addEventListener('click', event => { if (event.target === item) item.close(); });
    item.addEventListener('close', () => { if (location.hash === `#${item.id}`) history.replaceState(null, '', location.pathname + location.search); });
  });
  const hashed = location.hash && document.getElementById(decodeURIComponent(location.hash.slice(1)));
  if (hashed instanceof HTMLDialogElement && hashed.id !== 'key-dialog') hashed.showModal();

  const confirmDialog = document.querySelector('#confirm-dialog');
  // Styled replacement for window.confirm. Resolves true only when the action button is used.
  function confirmAction({ confirm: message, confirmTitle, confirmAction: action, danger }) {
    const ok = document.querySelector('#confirm-ok');
    document.querySelector('#confirm-title').textContent = confirmTitle || '确认操作';
    document.querySelector('#confirm-message').textContent = message;
    ok.textContent = action || '确定';
    ok.classList.toggle('danger', danger !== undefined);
    confirmDialog.returnValue = '';
    confirmDialog.showModal();
    return new Promise(resolve => confirmDialog.addEventListener('close', () => resolve(confirmDialog.returnValue === 'ok'), { once: true }));
  }
  document.querySelector('#confirm-ok')?.addEventListener('click', () => confirmDialog.close('ok'));

  document.querySelectorAll('form[data-api]').forEach(form => form.addEventListener('submit', async event => {
    event.preventDefault();
    if (form.dataset.confirm && !(await confirmAction(form.dataset))) return;
    const button = form.querySelector('button[type="submit"]');
    if (button?.disabled) return;
    if (button) button.disabled = true;
    const error = form.querySelector('.form-error');
    if (error) error.hidden = true;
    const data = Object.fromEntries(new FormData(form));
    form.querySelectorAll('input[type="checkbox"]').forEach(input => { data[input.name] = input.checked; });
    if (typeof data.enabled === 'string') data.enabled = data.enabled === 'true';
    try {
      const response = await fetch(form.dataset.api, { method: 'POST', credentials: 'same-origin', redirect: 'error', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }, body: JSON.stringify(data) });
      const result = await readJson(response);
      if (!response.ok) {
        if (response.status === 401 && result.error?.code === 'admin_unauthorized') { window.location.assign('/admin/login'); return; }
        throw new Error(result.error?.message || '操作失败，请重试。');
      }
      form.querySelectorAll('input[type="password"]').forEach(input => { input.value = ''; });
      if (form.hasAttribute('data-key-result')) {
        issued.value = result.api_key || result.secret || '';
        keyTitle.textContent = form.dataset.keyTitle || 'API Key';
        keyNote.textContent = form.dataset.keyNote || '仅显示一次，请立即保存。';
        form.closest('dialog')?.close();
        keyDialog.dataset.return = result.app ? `/admin/apps/${encodeURIComponent(result.app.id)}` : location.pathname;
        keyDialog.showModal();
        return;
      }
      if (result.ping) {
        const p = result.ping;
        notify(p.ok ? `Webhook 正常：HTTP ${p.status}，${p.durationMs} ms` : `Webhook 测试失败：${p.error}`);
        return;
      }
      if (form.dataset.redirect) window.location.assign(form.dataset.redirect);
      else if (form.hasAttribute('data-reload')) {
        // Do not reopen the dialog this form was submitted from.
        if (form.closest('dialog')) history.replaceState(null, '', location.pathname + location.search);
        try { sessionStorage.setItem('imc_notice', form.dataset.success || '操作已完成'); } catch {}
        window.location.reload();
      }
      else notify(form.dataset.success || '操作已完成');
    } catch (failure) {
      // A rejected inline change (e.g. demoting the last administrator) reverts the control.
      if (form.hasAttribute('data-auto-submit')) form.reset();
      if (error) { error.textContent = failure.message || '网络异常，请重试。'; error.hidden = false; }
      else notify(failure.message || '网络异常，请重试。');
    } finally { if (button) button.disabled = false; }
  }));

  // Filters apply as soon as a selection changes; API forms go through the
  // submit handler above, plain GET filters navigate.
  document.querySelectorAll('form[data-auto-submit]').forEach(form => form.addEventListener('change', () => form.dataset.api ? form.requestSubmit() : form.submit()));
})();
