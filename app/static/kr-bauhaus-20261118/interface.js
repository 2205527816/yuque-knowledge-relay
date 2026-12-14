'use strict';

async function renderArticleMath(root) {
  const formulas = root.querySelectorAll('[data-formula]');
  if (!formulas.length) return;
  window.articleMathRenderer ??= new Promise(resolve => {
    const script = document.createElement('script');
    script.src = '/static/vendor/katex-0.19.1/katex.min.js';
    script.onload = () => resolve(window.katex);
    script.onerror = () => {
      delete window.articleMathRenderer;
      script.remove();
      resolve(null);
    };
    document.head.append(script);
  });
  const renderer = await window.articleMathRenderer;
  for (const formula of formulas) {
    if (!formula.isConnected || !formula.hasAttribute('data-formula')) continue;
    try {
      if (renderer) {
        renderer.render(formula.dataset.formula, formula, {
          displayMode: formula.classList.contains('math-display'),
          output: 'mathml', trust: false, maxExpand: 100, maxSize: 20,
        });
      } else {
        formula.textContent = '公式待核对';
      }
    } catch {
      formula.textContent = '公式待核对';
    }
    formula.removeAttribute('data-formula');
  }
}

// 局部导航每次替换 DOM 后重新初始化当前页面；全局监听只注册一次。
function readExtensions(card) {
  return [...card.querySelectorAll('.extension')].map(row => ({
    Origin:row.dataset.origin || "", Word:row.dataset.word, Source:row.dataset.source, Edited:row.dataset.edited === "true",
    Explanation:row.querySelector('textarea').value, Selected:row.querySelector('input').checked,
  }));
}

function showExtensionOrigin(row, origin) {
  row.dataset.origin = origin || '';
  const badge = row.querySelector('.extension-origin');
  badge.replaceChildren();
  badge.hidden = !origin;
  if (origin === 'model') badge.textContent = '仅模型';
  else if (origin) {
    const url = new URL(origin,location.href);
    const label = new Map([['zdic.net','汉典'],['aws.amazon.com','AWS 中文'],['www.ibm.com','IBM 中文'],['kubernetes.io','Kubernetes 中文'],['cn.vuejs.org','Vue 中文']]).get(url.host);
    if (url.protocol !== 'https:' || !label) return;
    const link = document.createElement('a');
    link.href = url.href;
    link.target = '_blank';
    link.rel = 'noopener noreferrer';
    link.textContent = label;
    badge.append(link);
  }
  if (origin && row.dataset.edited === 'true') badge.append(' · 已编辑');
}

function extensionRow(item) {
  const row = document.getElementById('extension-template').content.firstElementChild.cloneNode(true);
  row.dataset.word = item.Word; row.dataset.edited = String(Boolean(item.Edited));
  row.dataset.source = item.Source;
  showExtensionOrigin(row,item.Origin);
  row.querySelector('span').textContent = item.Word;
  row.querySelector('input').checked = item.Selected;
  const field = row.querySelector('textarea');
  field.value = item.Explanation;
  field.setAttribute('aria-label',item.Word + '的补充释义');
  return row;
}

function checkExtensions(card) {
  const sources = new Map([['',card.querySelector('textarea').value]]);
  for (const row of card.querySelectorAll('.extension')) {
    const found = sources.get(row.dataset.source)?.includes(row.dataset.word);
    row.querySelector('.extension-warning').hidden = Boolean(found);
    row.querySelector('.extension-regenerate').disabled = !found;
    sources.set(row.dataset.word,row.querySelector('textarea').value);
  }
}

function restoreExtensions(card, items) {
  card.querySelector('.extensions').replaceChildren(...(items || []).map(extensionRow));
  checkExtensions(card);
}

function reviewDraft(terms, preview) {
  const state = document.getElementById('draft-state');
  const url = '/docs/' + terms.dataset.docId + '/save';
  const key = 'kr-draft:' + terms.dataset.owner + ':' + terms.dataset.docId;
  const entries = new Map();
  const pending = new Map();
  let timer, conflict = false;
  let queue = Promise.resolve();
  let stored = true;
  const report = message => { state.textContent = message; };
  const read = entry => ({ID: entry.id, Revision: entry.revision, Selected: entry.box.checked, Explanation: entry.text.value, Extensions:readExtensions(entry.card)});
  const same = (left, right) => left.Selected === right.Selected && left.Explanation === right.Explanation && JSON.stringify(left.Extensions || []) === JSON.stringify(right.Extensions || []);
  function register(card) {
    const box = card.querySelector('input[name=term_ids]');
    const entry = {box, card, text: card.querySelector('textarea'), revision: Number(card.dataset.revision), id: Number(box.value)};
    entries.set(entry.id, entry);
    if (card.dataset.extensions) restoreExtensions(card,JSON.parse(card.dataset.extensions));
  }
  for (const card of terms.querySelectorAll('.term-card')) register(card);
  function backup() {
    try {
      if (pending.size) sessionStorage.setItem(key, JSON.stringify([...pending.values()]));
      else sessionStorage.removeItem(key);
      stored = true;
    } catch { stored = false; }
  }
  function changed(event) {
    if (event.target.matches('.extension textarea')) {
      const row = event.target.closest('.extension');
      row.dataset.edited = 'true';
      showExtensionOrigin(row,row.dataset.origin);
    }
    const card = event.target.closest('.term-card');
    if (card) {
      checkExtensions(card);
      const entry = entries.get(Number(card.querySelector('input').value));
      pending.set(entry.id, read(entry));
    } else if (event.detail?.bulk) {
      for (const entry of entries.values()) if (event.detail.bulk.has(entry.box)) pending.set(entry.id, read(entry));
    } else return;
    backup();
    if (conflict) return;
    report('正在保存…');
    clearTimeout(timer);
    if (!event.isComposing) timer = setTimeout(flush, event.target.matches('textarea') ? 800 : 0);
  }
  function payload(body) {
    const batch = [...pending.values()];
    const versions = {};
    for (const entry of entries.values()) versions[entry.id] = entry.revision + Number(pending.has(entry.id));
    body.set('draft_changes', JSON.stringify(batch));
    body.set('confirmed_terms', JSON.stringify(versions));
    body.set('confirmed_library', terms.dataset.library);
    return batch;
  }
  function acknowledge(batch) {
    for (const saved of batch) {
      const entry = entries.get(saved.ID);
      entry.card.dataset.revision = String(++entry.revision);
      if (pending.get(saved.ID) === saved) pending.delete(saved.ID);
      else pending.set(saved.ID, read(entry));
    }
    backup();
    report(pending.size ? '正在保存…' : '所有修改已保存');
  }
  function warn(message) {
    clearTimeout(timer);
    conflict = true;
    report(message || '版本有冲突，修改已保留，请核对后再保存。');
  }
  function resolveConflict(remote) {
    const entry = entries.get(remote.ID);
    if (!entry || !pending.has(remote.ID)) return;
    warn('注释在另一页面有更新，请在对应词条选择保留的版本。');
    if (entry.card.querySelector('.term-conflict')) return;
    const panel = document.createElement('div');
    panel.className = 'term-conflict callout';
    panel.setAttribute('role','alert');
    const description = document.createElement('p');
    description.textContent = '云端' + (remote.Selected ? '已勾选' : '未勾选') + ' · ' + remote.Explanation;
    panel.append(description);
    for (const item of remote.Extensions || []) {
      const line = document.createElement('p');
      line.textContent = (item.Selected ? '已选 ' : '未选 ') + item.Word + ' · ' + item.Explanation;
      panel.append(line);
    }
    for (const local of [true,false]) {
      const choice = document.createElement('button');
      choice.type = 'button';
      choice.className = 'button small';
      choice.textContent = local ? '保留本页修改' : '使用云端内容';
      choice.onclick = () => {
        entry.revision = remote.Revision;
        entry.card.dataset.revision = String(entry.revision);
        if (local) pending.set(entry.id,read(entry));
        else {
          entry.text.value = remote.Explanation;
          entry.box.checked = remote.Selected;
          restoreExtensions(entry.card,remote.Extensions);
          pending.delete(entry.id);
        }
        panel.remove();
        backup();
        preview();
        conflict = Boolean(terms.querySelector('.term-conflict'));
        if (!conflict) {
          report(pending.size ? '正在保存…' : '所有修改已保存');
          flush();
        }
      };
      panel.append(choice);
    }
    entry.card.append(panel);
    if (terms.querySelector('.term-conflict') === panel) panel.scrollIntoView({block:'nearest'});
  }
  function send(action, body, automatic = false) {
    clearTimeout(timer);
    const result = queue.then(() => submit(action, body, automatic));
    queue = result.catch(() => {});
    return result;
  }
  async function submit(action, body, automatic) {
    if (conflict || !terms.isConnected) throw Error(state.textContent);
    if (automatic && !pending.size) return;
    const batch = payload(body);
    const response = await fetch(action, {method:'POST', headers:{Accept:'application/json'}, body, signal: AbortSignal.timeout(automatic ? 12000 : 180000)});
    const saved = response.headers.get('X-Draft-Saved') === '1';
    if (saved) acknowledge(batch);
    const result = await response.json();
    if (!saved && response.status === 409) {
      warn(result.error);
      for (const remote of result.conflicts || []) resolveConflict(remote);
    }
    if (!response.ok || !saved) throw Error(result.error || '请重新登录后保存');
    return result;
  }
  async function flush() {
    clearTimeout(timer);
    await queue;
    if (conflict || !terms.isConnected) return false;
    if (!pending.size) return true;
    const body = new FormData();
    body.set('_csrf', terms.elements._csrf.value);
    const saved = await send(url, body, true).then(() => true).catch(() => {
      if (!conflict) {
        report(stored ? '暂未同步，已暂存本页，将自动重试' : '未保存，请勿关闭页面');
        if (navigator.onLine && terms.isConnected) timer = setTimeout(flush, 5000);
      }
      return false;
    });
    if (!saved) return false;
    return !pending.size || flush();
  }
  terms.addEventListener('input', changed);
  terms.addEventListener('focusout', event => {
    if (window.krDelayedActionPending || !event.target.matches('textarea') || !pending.size || event.relatedTarget?.closest('button')) return;
    clearTimeout(timer);
    timer = setTimeout(flush, 0);
  });
  let restored;
  try { restored = JSON.parse(sessionStorage.getItem(key) || '[]'); } catch { restored = []; }
  for (const item of restored) {
    const entry = entries.get(item.ID);
    if (!entry) { warn('词条已变更，暂存内容需核对'); continue; }
    if (same(read(entry), item)) continue;
    const remote = read(entry);
    entry.box.checked = item.Selected;
    entry.text.value = item.Explanation;
    if (item.Extensions) restoreExtensions(entry.card,item.Extensions);
    pending.set(entry.id, item);
    if (entry.revision !== item.Revision) resolveConflict(remote);
  }
  if (restored.length) {
    if (!conflict) { backup(); timer = setTimeout(flush, 0); }
    preview();
  }
  const jobs = new Set();
  function reveal(element) {
    if (!element) return;
    const pane = terms.closest('#review-notes-scroll');
    if (pane) pane.scrollTop += element.getBoundingClientRect().top - pane.getBoundingClientRect().top - 32;
    element.animate([{outline:'2px solid var(--cyan)'},{outline:'2px solid transparent'}],{duration:1300});
  }
  terms.addEventListener('click', event => {
    const button = event.target.closest('.extension-regenerate, .extension-delete');
    if (!button) return;
    const card = button.closest('.term-card');
    const row = button.closest('.extension');
    if (button.matches('.extension-delete')) {
      if (confirm('删除「' + row.dataset.word + '」的补充释义？')) {
        row.remove();
        card.dispatchEvent(new Event('input',{bubbles:true}));
      }
      return;
    }
    const replace = row, word = row.dataset.word, source = row.dataset.source;
    const entry = entries.get(Number(card.querySelector('input').value));
    generate('/docs/' + terms.dataset.docId + '/terms/' + entry.id + '/extension',button,word,{source,replace,entry});
  });
  async function generate(action, button, word, extension) {
    const target = button.closest('.term-card');
    const input = document.getElementById('new-term');
    const name = target && !extension ? target.querySelector('label span').textContent : word;
    const job = target || name;
    const before = extension && read(extension.entry);
    if (!name) return;
    if (jobs.has(job)) return report('正在生成释义，请稍候');
    jobs.add(job);
    const notice = document.createElement('p');
    notice.setAttribute('role','status');
    notice.className = 'term-job';
    notice.textContent = '正在生成「' + name + '」的释义…';
    (target || document.getElementById('term-jobs')).append(notice);
    if (target) button.disabled = true;
    else if (input.value.trim() === name) input.value = '';
    try {
      if (!await flush()) throw Error('请先同步草稿');
      if (!terms.isConnected) return;
      if (extension && !same(before,read(extension.entry))) throw Error('选词后释义有变化，已保留编辑，请核对');
      const body = new FormData();
      body.set('_csrf', terms.elements._csrf.value);
      body.set('term',name);
      body.set('local_term','1');
      payload(body);
      body.set('draft_changes','[]');
      if (extension) {
        body.set('word',word);
        body.set('source',extension.source);
        body.set('regenerate',extension.replace ? '1' : '0');
      }
      let placement;
      const submitGeneration = () => fetch(action,{method:'POST',headers:{Accept:'application/json'},body,signal:AbortSignal.timeout(180000)});
      if (!target) {
        body.set('locate','1');
        const located=await submitGeneration();
        if (!located.ok) throw Error((await located.json()).error || '检索失败');
        placement=await located.json();
        if (!terms.isConnected) return;
        body.delete('locate');
        body.set('location',JSON.stringify(placement));
        const parent=entries.get(placement.Parent)?.card;
        if (placement.Existing) {
          notice.remove();
          reveal(placement.Level===1 ? parent : parent?.querySelectorAll('.extension')[placement.Position]);
          report('「'+name+'」已存在，原释义和勾选已保留');
          return;
        }
        if (placement.Level>1) {
          if (!parent) throw Error('释义有更新，请刷新后核对');
          const list=parent.querySelector('.extensions');
          list.insertBefore(notice,list.querySelectorAll('.extension')[placement.Position] || null);
        } else terms.insertBefore(notice,entries.get(placement.Before)?.card || null);
        reveal(notice);
      }
      const response = await submitGeneration();
      if (!response.ok) throw Error((await response.json()).error || '生成失败');
      if (extension) {
        const {explanation,origin} = await response.json();
        if (!target.isConnected) return;
        const {entry,source,replace} = extension;
        if (!explanation || conflict || !same(before,read(entry)) || (replace && !replace.isConnected)) throw Error('生成期间释义有变化，已保留编辑，请核对');
        replace.querySelector('textarea').value = explanation;
        replace.dataset.edited='false';
        showExtensionOrigin(replace,origin);
        notice.remove();
        target.dispatchEvent(new Event('input',{bubbles:true}));
        await flush();
        return;
      }
      const template = document.createElement('template');
      template.innerHTML = await response.text();
      if (!terms.isConnected) return;
      const card = template.content.querySelector('.term-card');
      if (!card || response.redirected) throw Error('请刷新后核对生成结果');
      const id = Number(card.querySelector('input').value);
      const existing = entries.get(id);
      if (!existing) {
        terms.querySelector('#empty-terms')?.remove();
        terms.querySelector('.term-bulk').hidden = false;
        const double = document.querySelector('.term-double');
        if (double) double.hidden = false;
        notice.before(card);
        reveal(card);
        register(card);
      } else if (placement?.Level>1) {
        if (pending.has(id) || existing.revision+1 !== Number(card.dataset.revision)) throw Error('释义已更新，请刷新核对，当前编辑已保留');
        existing.revision++;
        existing.card.dataset.revision=card.dataset.revision;
        restoreExtensions(existing.card,JSON.parse(card.dataset.extensions));
        reveal(existing.card.querySelectorAll('.extension')[placement.Position]);
      } else if (target && existing.card === target) {
        if (pending.has(id) || existing.revision+1 !== Number(card.dataset.revision)) throw Error('生成期间词条有变动，已保留当前编辑');
        existing.text.value = card.querySelector('textarea').value;
        checkExtensions(target);
        existing.revision++;
        target.dataset.revision = card.dataset.revision;
        target.querySelector('.term-sources').replaceWith(card.querySelector('.term-sources'));
      } else {
        report('「'+name+'」已存在，原释义和勾选已保留');
      }
      notice.remove();
      preview();
    } catch (error) {
      if (!terms.isConnected) return;
      notice.textContent = '「' + name + '」' + (error.name === 'Error' ? error.message : '生成结果未确认') + ' ';
      const retry = document.createElement('button');
      retry.type = 'button';
      retry.className = 'text-button';
      retry.textContent = '重试';
      retry.onclick = () => { notice.remove(); if (button.isConnected) generate(action, button, name, extension); };
      notice.append(retry);
    } finally {
      jobs.delete(job);
      if (target) button.disabled = false;
      if (target) checkExtensions(target);
    }
  }
  return {send, flush, register, generate, busy:() => jobs.size > 0, dirty:() => pending.size > 0, stored:() => stored, terms};
}

function initKnowledgeRelayPage() {
window.krDraft = null;

const byId = id => document.getElementById(id);
const queue = byId('batch-form');
const terms = byId('terms-form');
const splitReview = matchMedia('(min-width: 821px) and (min-height: 500px)');
const review = document.querySelector('.review-layout');
if (review) renderArticleMath(review);

for (const button of document.querySelectorAll('[data-open-import]')) {
  button.addEventListener('click', () => byId('import-dialog').showModal());
}
for (const select of document.querySelectorAll('[data-submit-filter]')) {
  select.addEventListener('change', () => select.form.requestSubmit());
}

const batchChecks = queue ? [...queue.querySelectorAll('.doc-check')] : [];
function updateSelection() {
  const count = batchChecks.filter(check => check.checked).length;
  byId('batch-toolbar').hidden = count === 0;
  byId('selection-count').textContent = '已选 ' + count + ' 篇';
}
if (queue) {
  queue.addEventListener('change', updateSelection);
  window.addEventListener('pageshow', updateSelection);
  for (const button of document.querySelectorAll('[data-select-page], [data-clear-selection]')) {
    button.addEventListener('click', () => {
      const checked = button.hasAttribute('data-select-page');
      for (const check of batchChecks) check.checked = checked;
      updateSelection();
      if (!checked) document.querySelector('[data-select-page]')?.focus();
    });
  }
  for (const image of queue.querySelectorAll('.row-scene img')) {
    const removeScene = () => {
      image.closest('.article-window').classList.remove('has-scene');
      image.parentElement.remove();
    };
    image.addEventListener('error', removeScene, {once: true});
    if (image.complete && !image.naturalWidth) removeScene();
  }
}

if (!window.krGlobalEvents) {
  window.krGlobalEvents = true;
  window.addEventListener('online', () => window.krDraft?.flush());
  window.addEventListener('beforeunload', event => {
    const draft = window.krDraft;
    if (draft?.dirty() && !draft.stored()) { event.preventDefault(); event.returnValue = ''; }
  });

  function keepActionSize(button) {
    const rect = button.getBoundingClientRect();
    const width = rect.width + 'px';
    const height = rect.height + 'px';
    button.style.width = width;
    button.style.minWidth = width;
    button.style.maxWidth = width;
    button.style.height = height;
    button.style.minHeight = height;
    button.style.maxHeight = height;
    button.classList.add('action-skeleton');
    button.setAttribute('aria-busy', 'true');
    button.setAttribute('aria-disabled', 'true');
  }

  async function submitReviewAction(form, button, action) {
    if (window.krDelayedActionPending) return;
    window.krDelayedActionPending = true;
    const feedback = document.getElementById('review-submit-error');
    if (feedback) feedback.hidden = true;
    const style = button.getAttribute('style');
    const draft = window.krDraft;
    const body = new FormData(form, button);
    for (const name of [...body.keys()]) {
      if (name === 'term_ids' || name.startsWith('explanation_')) body.delete(name);
    }
    const section = form.closest('.review-view');
    section.inert = true;
    keepActionSize(button);
    let failure = '暂时无法确认操作是否提交成功，请重试。';
    try {
      const result = await draft.send(action, body);
      if (new URL(action,location.href).pathname.endsWith('/save')) return;
      if (!result?.url) throw Error(failure);
      if (!form.isConnected) return;
      const url = new URL(result.url, location.href);
      if (window.krLoadPage) {
        await window.krLoadPage(url);
      } else {
        location.assign(url.href);
      }
    } catch (error) {
      if (error.message && error.name === 'Error') failure = error.message;
      if (feedback?.isConnected) {
        feedback.hidden = false;
        feedback.textContent = failure;
      }
    } finally {
      window.krDelayedActionPending = false;
      section.inert = false;
      if (style === null) button.removeAttribute('style');
      else button.setAttribute('style', style);
      button.classList.remove('action-skeleton');
      button.removeAttribute('aria-busy');
      button.removeAttribute('aria-disabled');
    }
  }

  document.addEventListener('submit', event => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement)) return;
    if (form.id === 'batch-form' && !form.querySelector('.doc-check:checked')) {
      event.preventDefault();
      return;
    }
    const confirmations = {
      purge: '永久删除所选的本地回收站记录？',
      trash: '将所选文章移入回收站？',
    };
    const message = form.id === 'batch-form' ? confirmations[byId('batch-action').value] :
      event.submitter?.dataset.confirm || form.dataset.confirm;
    if (message && !window.confirm(message)) {
      event.preventDefault();
      return;
    }
    const submitter = event.submitter;
    if (event.defaultPrevented || !submitter) return;
    const action = submitter.getAttribute('formaction') || form.action;
    if (window.krDraft && form.closest('.review-view')) {
      event.preventDefault();
      if (form.matches('.add-term-form') || submitter.matches('.term-regenerate')) {
        window.krDraft.generate(action, submitter, form.elements.term?.value.trim());
        return;
      }
      if (window.krDraft.busy() && !new URL(action, location.href).pathname.endsWith('/save')) {
        const feedback = document.getElementById('review-submit-error');
        feedback.textContent = '仍有词条在生成，完成后请核对再提交。';
        feedback.hidden = false;
        return;
      }
      submitReviewAction(form, submitter, action);
    }
  });
}

const batchProgress = byId('batch-progress');
if (batchProgress) {
  let busy = Number(batchProgress.dataset.writing) > 0 || Number(batchProgress.dataset.supplements) > 0 || Boolean(batchProgress.dataset.batch);
  let dismissed = false;
  const bar = byId('batch-bar');
  const title = byId('batch-title');
  const meta = byId('batch-meta');
  const detail = byId('batch-detail');
  const dismiss = byId('dismiss-progress');
  const refresh = document.createElement('button');
  refresh.type = 'button';
  refresh.className = 'text-button';
  refresh.textContent = '刷新列表';
  refresh.hidden = true;
  dismiss.before(refresh);
  refresh.addEventListener('click', () => location.reload());
  dismiss.addEventListener('click', () => {
    batchProgress.hidden = true;
    dismissed = true;
  });
  async function pollProgress() {
    window.krProgressController?.abort();
    if (document.hidden) return;
    const controller = new AbortController();
    window.krProgressController = controller;
    let current = false;
    try {
      const params = new URLSearchParams();
      if (batchProgress.dataset.batch) params.set('batch', batchProgress.dataset.batch);
      const response = await fetch('/api/progress?' + params, {
        cache: 'no-store',
        signal: controller.signal,
      });
      if (!response.ok) return;
      const {batch, writes, supplements} = await response.json();
      const importing = batch?.status === 'running';
      current = importing || writes > 0 || supplements > 0;
      const justFinished = busy && !current;
      if (current) dismissed = false;
      if (justFinished) batchProgress.dataset.batch = '';
      if (current || justFinished) {
        title.textContent = importing ? '文章处理进度' : writes > 0 ? '语雀写回进度' : supplements > 0 ? '注释词倍增进度' : '本轮处理已结束';
        bar.value = importing ? batch.pct : 100;
        if (!importing && current) bar.removeAttribute('value');
        meta.textContent = importing ? batch.done + ' / ' + batch.total + ' 已完成' : '';
        const article = batch?.current;
        const details = [];
        if (importing) details.push([article?.title, article?.stage_detail].filter(Boolean).join(' · ') || '等待处理');
        if (writes > 0) details.push('待写回 ' + writes + ' 篇');
        if (supplements > 0) details.push('倍增中 ' + supplements + ' 篇');
        detail.textContent = current ? details.join(' · ') : '刷新可查看最新状态';
        dismiss.hidden = current;
        refresh.hidden = current;
        batchProgress.hidden = dismissed;
      }
      busy = current;
    } catch {
      if (busy && !controller.signal.aborted) detail.textContent = '暂未能读取进度，正在重试';
    } finally {
      if (batchProgress.isConnected && window.krProgressController === controller) {
        window.krProgressTimer = window.setTimeout(pollProgress, current || busy ? 1500 : 20000);
      }
    }
  }
  window.krProgressVisibility = pollProgress;
  document.addEventListener('visibilitychange', window.krProgressVisibility);
  pollProgress();
}

const editProfile = byId('edit-profile');
if (editProfile) {
  const form = byId('profile-form');
  const reading = byId('profile-reading');
  editProfile.addEventListener('click', () => {
    const editing = form.hidden;
    form.hidden = !editing;
    reading.hidden = editing;
    editProfile.setAttribute('aria-expanded', String(editing));
    editProfile.textContent = editing ? '收起编辑' : '编辑档案';
    if (editing) byId('profile-content').focus();
  });
}

if (terms) {
  const checkboxes = () => [...terms.querySelectorAll('input[name="term_ids"]')];
  const preview = byId('preview-wrap');
  let timer;
  let request;
  function updateTermCount() {
    const boxes = checkboxes();
    const selected = boxes.filter(input => input.checked).length;
    byId('term-selection-count').textContent = '已选 ' + selected + ' / ' + boxes.length;
  }
  function schedulePreview() {
    updateTermCount();
    clearTimeout(timer);
    request?.abort();
    timer = setTimeout(async () => {
      request = new AbortController();
      try {
        const body = new FormData(terms);
        for (const card of terms.querySelectorAll('.term-card')) {
          body.set('extensions_' + card.querySelector('input[name=term_ids]').value,JSON.stringify(readExtensions(card)));
        }
        const response = await fetch('/docs/' + terms.dataset.docId + '/preview', {
          method: 'POST', body, signal: request.signal,
        });
        if (response.ok) {
          preview.innerHTML = await response.text();
          renderArticleMath(preview);
        }
      } catch { /* 下一次编辑重新请求预览。 */ }
    }, 300);
  }
  terms.addEventListener('input', schedulePreview);
  window.krDraft = reviewDraft(terms, schedulePreview);
  window.addEventListener('pageshow', () => { if (terms.isConnected) updateTermCount(); }, {once:true});
  updateTermCount();
  for (const button of terms.querySelectorAll('[data-select-terms]')) {
    button.addEventListener('click', () => {
      const selected = button.dataset.selectTerms === 'yes';
      const bulk = new Set(checkboxes().filter(input => input.checked !== selected));
      for (const input of bulk) input.checked = selected;
      if (bulk.size) terms.dispatchEvent(new CustomEvent('input',{detail:{bulk}}));
    });
  }
}

if (review) {
  const bars = [...review.querySelectorAll('.review-scrollbar')];
  const panes = [...review.querySelectorAll('.review-pane-scroll')].map((scroll, index) => ({
    scroll,
    column: scroll.parentElement,
    content: scroll.querySelector('.review-pane-content'),
    bar: bars[index],
    position: 0,
  }));
  const scrollRail = review.querySelector('.review-scroll-rail');
  const resizeRail = review.querySelector('.review-resize-rail');
  const handle = review.querySelector('.review-resize-handle');
  const clamp = (value, min, max) => Math.max(min, Math.min(max, value));
  const height = () => scrollRail.offsetHeight;
  const availableWidth = () => review.getBoundingClientRect().width - scrollRail.getBoundingClientRect().width;
  let readerShare;
  const currentShare = () => readerShare ?? panes[0].column.getBoundingClientRect().width / availableWidth();

  function limits() {
    const style = getComputedStyle(review);
    let top = 0;
    for (let box = review; box; box = box.offsetParent) top += box.offsetTop;
    const remaining = document.documentElement.clientHeight - top;
    // Preserve the minimum usable space when a long title or notice pushes the rail down.
    const space = Math.min(review.clientHeight, Math.max(parseFloat(style.minHeight), remaining));
    const max = Math.max(0, Math.floor(space - resizeRail.offsetHeight - parseFloat(style.paddingBottom)));
    const required = parseFloat(style.minHeight) - resizeRail.offsetHeight - parseFloat(style.paddingBottom);
    return {min: Math.min(max, Math.max(required, 280)), max};
  }
  function syncBar(pane) {
    if (pane.column.hidden) return;
    const {scroll, bar} = pane;
    const overflow = scroll.scrollHeight - scroll.clientHeight;
    pane.position = scroll.scrollTop;
    bar.disabled = overflow <= 1;
    bar.value = overflow > 1 ? 100 * pane.position / overflow : 0;
  }
  function updateLayout(requestedHeight) {
    if (!splitReview.matches) return;
    const notes = panes[1];
    if (!notes.column.hidden) {
      const fixed = notes.column.offsetHeight - notes.scroll.offsetHeight;
      review.style.setProperty('--notes-min', (fixed + 110 + resizeRail.offsetHeight + parseFloat(getComputedStyle(review).paddingBottom)) + 'px');
    }
    const {min, max} = limits();
    if (requestedHeight === undefined && review.style.getPropertyValue('--review-window-height') && height() < min) requestedHeight = min;
    if (requestedHeight !== undefined) {
      review.style.setProperty('--review-window-height', clamp(Math.round(requestedHeight), min, max) + 'px');
    }
    review.style.setProperty('--review-fit-limit', max + 'px');
    if (!notes.column.hidden) {
      const rect = notes.scroll.getBoundingClientRect();
      notes.bar.style.setProperty('--notes-top', (rect.top - scrollRail.getBoundingClientRect().top) + 'px');
      notes.bar.style.setProperty('--notes-height', rect.height + 'px');
    }
    const currentHeight = height();
    const columns = readerShare === 0 ? '仅显示注释' : readerShare === 1 ? '仅显示正文' :
      '正文占双栏的 ' + Math.round(currentShare() * 100) + '%';
    handle.setAttribute('aria-valuemin', min);
    handle.setAttribute('aria-valuemax', max);
    handle.setAttribute('aria-valuenow', currentHeight);
    handle.setAttribute('aria-valuetext', '高度 ' + currentHeight + ' 像素，' + columns);
    panes.forEach(syncBar);
  }
  function syncVisibility() {
    panes.forEach((pane, index) => {
      const hidden = splitReview.matches && readerShare === index;
      if (pane.column.hidden === hidden) return;
      pane.column.hidden = pane.bar.hidden = hidden;
      if (!hidden) pane.scroll.scrollTop = pane.position;
    });
  }
  function setReaderShare(value) {
    readerShare = clamp(value, 0, 1);
    review.style.setProperty('--review-reader-share', readerShare + 'fr');
    review.style.setProperty('--review-notes-share', (1 - readerShare) + 'fr');
    syncVisibility();
  }

  let frame = 0;
  function queueLayout() {
    if (frame) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      updateLayout();
    });
  }
  const observer = new ResizeObserver(queueLayout);
  observer.observe(review);
  for (const child of panes[1].column.children) observer.observe(child);
  window.addEventListener('resize', queueLayout);
  splitReview.addEventListener('change', () => {
    syncVisibility();
    queueLayout();
  });
  for (const pane of panes) {
    const {scroll, content, bar} = pane;
    scroll.addEventListener('scroll', () => syncBar(pane), {passive: true});
    bar.addEventListener('input', () => {
      scroll.scrollTop = (scroll.scrollHeight - scroll.clientHeight) * bar.valueAsNumber / 100;
    });
    observer.observe(scroll);
    observer.observe(content);
  }

  let drag;
  handle.addEventListener('pointerdown', event => {
    if (event.button !== 0 || drag) return;
    drag = {id: event.pointerId, x: event.clientX, y: event.clientY, height: height(),
      share: currentShare(), width: availableWidth(), moved: false, movedWidth: false};
    handle.focus({preventScroll: true});
    handle.setPointerCapture(event.pointerId);
    review.classList.add('resizing');
    event.preventDefault();
  });
  function followDrag(event) {
    if (drag?.id !== event.pointerId || !splitReview.matches) return;
    const dx = event.clientX - drag.x;
    const dy = event.clientY - drag.y;
    if (!dx && !dy && !drag.moved) return;
    drag.moved = true;
    if (dx || drag.movedWidth) {
      drag.movedWidth = true;
      setReaderShare(drag.share + dx / drag.width);
    }
    updateLayout(drag.height + dy);
  }
  handle.addEventListener('pointermove', followDrag);
  handle.addEventListener('pointerup', followDrag);
  handle.addEventListener('lostpointercapture', () => {
    drag = null;
    review.classList.remove('resizing');
  });
  handle.addEventListener('keydown', event => {
    if (!splitReview.matches) return;
    if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      event.preventDefault();
      const currentHeight = height();
      const step = event.key === 'ArrowLeft' ? -.05 : .05;
      setReaderShare(currentShare() + step);
      updateLayout(currentHeight);
      return;
    }
    const {min, max} = limits();
    const choices = {ArrowUp: height() - 32, ArrowDown: height() + 32, Home: min, End: max};
    if (!Object.hasOwn(choices, event.key)) return;
    event.preventDefault();
    updateLayout(choices[event.key]);
  });

  function initReadingSettings() {
    const panel = byId('reading-settings');
    const toggle = byId('reading-toggle');
    if (!panel || !toggle || !terms) return;
    if (!panel.showPopover) { panel.hidden = true; return; }
    toggle.hidden = false;
    panel.querySelectorAll('[data-face=kai], [data-face=fang]').forEach(button => {
      button.title = '使用本机' + button.textContent + '，未安装时使用宋体系列';
    });
    const size = byId('reading-size');
    const linked = byId('reading-notes');
    const buttons = [...panel.querySelectorAll('[data-face]')];
    const steps = panel.querySelectorAll('[data-step]');
    const key = 'kr:reading:v1:' + terms.dataset.owner;
    const defaultSize = () => parseInt(getComputedStyle(review).getPropertyValue('--reading-default'), 10);
    const normalize = value => clamp(Math.round(value), Number(size.min), Number(size.max));
    let prefs = {};
    try { prefs = JSON.parse(localStorage.getItem(key)) || {}; } catch {}
    let face = buttons.some(button => button.dataset.face === prefs.face) ? prefs.face : 'song';
    let pixels = Number.isFinite(prefs.size) ? normalize(prefs.size) : null;
    linked.checked = prefs.notes === true;

    function anchors() {
      if (!splitReview.matches) return [];
      return panes.flatMap(({scroll, column, content}, index) => {
        if (column.hidden || !scroll.scrollTop) return [];
        const top = scroll.getBoundingClientRect().top;
        const blocks = index ? content.querySelectorAll('.term-card') : content.querySelectorAll('.article > *');
        const block = Array.from(blocks).find(item => item.getBoundingClientRect().bottom > top);
        if (!block) return [];
        const rect = block.getBoundingClientRect();
        const offset = rect.top - top;
        const ratio = Math.max(0, -offset) / Math.max(rect.height, 1);
        return [() => {
          const next = block.getBoundingClientRect();
          scroll.scrollTop += next.top - scroll.getBoundingClientRect().top + next.height * ratio - Math.max(0, offset);
        }];
      });
    }
    function apply(save = true) {
      const restore = save ? anchors() : [];
      const current = pixels ?? defaultSize();
      review.dataset.face = face;
      if (pixels === null) review.style.removeProperty('--reading-size');
      else review.style.setProperty('--reading-size', current + 'px');
      review.classList.toggle('reading-linked', linked.checked);
      size.value = current;
      for (const button of buttons) button.setAttribute('aria-pressed', String(button.dataset.face === face));
      for (const step of steps) step.disabled = current === normalize(current + Number(step.dataset.step));
      if (!save) return;
      for (const reposition of restore) reposition();
      queueLayout();
      try {
        if (pixels === null && face === 'song' && !linked.checked) localStorage.removeItem(key);
        else localStorage.setItem(key, JSON.stringify({face, size: pixels, notes: linked.checked}));
      } catch {}
    }
    function positionPanel() {
      if (!panel.matches(':popover-open')) return;
      const rect = toggle.getBoundingClientRect();
      const titleBottom = byId('review-title').getBoundingClientRect().bottom;
      panel.style.setProperty('--reading-right', Math.max(12, window.innerWidth - rect.right) + 'px');
      panel.style.setProperty('--reading-top', Math.max(12, Math.min(Math.max(rect.bottom, titleBottom) + 6, window.innerHeight - panel.offsetHeight - 12)) + 'px');
    }
    panel.addEventListener('beforetoggle', event => {
      if (event.newState === 'open') {
        size.value = pixels ?? defaultSize();
        requestAnimationFrame(positionPanel);
      }
    });
    panel.addEventListener('toggle', () => {
      if (panel.matches(':popover-open')) {
        positionPanel();
        window.addEventListener('resize', positionPanel);
      } else window.removeEventListener('resize', positionPanel);
    });
    for (const button of buttons) button.addEventListener('click', () => { face = button.dataset.face; apply(); });
    for (const step of steps) step.addEventListener('click', () => {
      pixels = normalize((pixels ?? defaultSize()) + Number(step.dataset.step));
      apply();
    });
    function commitSize() {
      if (Number.isFinite(size.valueAsNumber)) pixels = normalize(size.valueAsNumber);
      apply();
    }
    size.addEventListener('change', commitSize);
    size.addEventListener('input', () => { if (size.value && size.validity.valid) commitSize(); });
    size.addEventListener('keydown', event => {
      if (event.key === 'Enter') { event.preventDefault(); commitSize(); size.select(); }
    });
    linked.addEventListener('change', () => apply());
    byId('reading-reset').addEventListener('click', () => {
      pixels = null;
      face = 'song';
      linked.checked = false;
      apply();
    });
    apply(false);
  }
  initReadingSettings();
  // Restore the review layout and scroll positions when a form returns to the same article.
  const reviewKey = 'review-position:' + review.dataset.articleId;
  let saved;
  try {
    saved = JSON.parse(sessionStorage.getItem(reviewKey));
    sessionStorage.removeItem(reviewKey);
  } catch { /* 浏览器可能禁止会话存储。 */ }
  if (splitReview.matches && Number.isFinite(saved?.readerShare)) setReaderShare(saved.readerShare);
  updateLayout(Number.isFinite(saved?.height) ? saved.height : undefined);
  if (splitReview.matches && Array.isArray(saved?.tops)) {
    panes.forEach((pane, index) => {
      if (!Number.isFinite(saved.tops[index])) return;
      pane.position = saved.tops[index];
      if (!pane.column.hidden) pane.scroll.scrollTop = pane.position;
    });
  }
  review.addEventListener('submit', event => {
    const action = event.submitter?.getAttribute('formaction') || event.target.action;
    if (!splitReview.matches || new URL(action, location.href).pathname.endsWith('/write')) return;
    const tops = panes.map(pane => pane.column.hidden ? pane.position : pane.scroll.scrollTop);
    try {
      sessionStorage.setItem(reviewKey, JSON.stringify({height: height(), readerShare, tops}));
    } catch { /* 浏览器可能禁止会话存储。 */ }
  });
}

if (!review) {
  const updateHeader = () => document.documentElement.classList.toggle('scrolled', window.scrollY > 26);
  window.addEventListener('scroll', updateHeader, {passive: true});
  updateHeader();
}

}

initKnowledgeRelayPage();
