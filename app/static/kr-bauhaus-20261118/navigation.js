(() => {
  'use strict';

  let main = document.getElementById('main');
  if (!main) return;

  let controller;
  let pageScript;
  let navigating = false;
  let cloudFrame;
  let cloudHideTimer;
  let cloudPose;
  let landingHandle;
  let lastHorizontalDirection;
  const reduceCloudMotion = matchMedia('(prefers-reduced-motion: reduce)');
  const scriptVersion = '20261214-reading-1';
  const cloudMarkup = '<svg id="loading-cloud" viewBox="0 0 52 28" aria-hidden="true" focusable="false"><path d="M9 8 C11 0 22 0 25 6 C31 3 37 9 33 15 C41 9 46 17 52 15 Q49 19 43 17 C35 18 33 26 23 26 Q16 26 12 22 C7 25 1 22 2 17 C-2 12 2 7 9 8 Z M11 10 C4 14 10 21 14 17 Q16 14 12 14 C16 11 18 17 15 19 C9 24 3 15 11 10 Z M30 14 C33 10 27 9 27 13 C28 22 39 9 46 15 C39 12 33 22 28 18 C22 14 28 6 32 11 Q33 13 30 14 Z" fill="currentColor" fill-rule="evenodd"></path></svg>';

  const query = (selector, root = document) => root.querySelector(selector);
  const queryAll = (selector, root = document) => Array.from(root.querySelectorAll(selector));

  function directionValue(value) {
    return value > 0 ? 1 : value < 0 ? -1 : 0;
  }

  function rememberedDirection(handle) {
    const value = handle?.dataset.cloudDirection;
    if (value === 'right') return 1;
    if (value === 'left') return -1;
    return lastHorizontalDirection || 0;
  }

  function setHandleDirection(handle, direction) {
    const normalized = directionValue(direction) || rememberedDirection(handle) || -1;
    lastHorizontalDirection = normalized;
    if (handle) handle.dataset.cloudDirection = normalized > 0 ? 'right' : 'left';
  }

  function bindHandleDirection(handle) {
    if (!handle || handle.dataset.cloudDirectionBound) return;
    handle.dataset.cloudDirectionBound = 'true';
    const existing = rememberedDirection(handle);
    if (existing) setHandleDirection(handle, existing);
    let previous;
    handle.addEventListener('pointerdown', event => {
      previous = {x: event.clientX, y: event.clientY};
    });
    handle.addEventListener('pointermove', event => {
      if (!previous || event.buttons === 0) return;
      const dx = event.clientX - previous.x;
      if (Math.abs(dx) > .35) setHandleDirection(handle, Math.sign(dx));
      previous = {x: event.clientX, y: event.clientY};
    });
    const reset = () => { previous = undefined; };
    handle.addEventListener('pointerup', reset);
    handle.addEventListener('pointercancel', reset);
    handle.addEventListener('lostpointercapture', reset);
    handle.addEventListener('keydown', event => {
      if (event.key === 'ArrowLeft') setHandleDirection(handle, -1);
      if (event.key === 'ArrowRight') setHandleDirection(handle, 1);
    });
  }

  function ensureCloudLayer() {
    let layer = query('#loading-cloud-layer');
    if (!layer) {
      layer = document.createElement('div');
      layer.id = 'loading-cloud-layer';
      layer.setAttribute('aria-hidden', 'true');
      layer.hidden = true;
      layer.innerHTML = cloudMarkup;
      document.body.append(layer);
    }
    if (!query('svg#loading-cloud', layer)) {
      layer.innerHTML = cloudMarkup;
    }
    return {layer, cloud: query('#loading-cloud', layer)};
  }

  const cloudUi = ensureCloudLayer();
  const {layer: cloudLayer, cloud} = cloudUi;
  bindHandleDirection(query('.review-resize-handle', main));

  function drawCloud(pose) {
    const direction = directionValue(pose.direction) || lastHorizontalDirection || rememberedDirection(landingHandle) || -1;
    lastHorizontalDirection = direction;
    cloudPose = {...pose, direction};
    const {x, y, scale, opacity = 1} = cloudPose;
    const scaleX = direction > 0 ? -scale : scale;
    cloud.style.transform = 'translate(' + x + 'px, ' + y + 'px) translate(-50%, -50%) scale(' + scaleX + ', ' + scale + ')';
    cloud.style.opacity = String(opacity);
    cloud.dataset.direction = direction > 0 ? 'right' : 'left';
  }

  function hideCloud() {
    cancelAnimationFrame(cloudFrame);
    window.clearTimeout(cloudHideTimer);
    cloudFrame = undefined;
    cloudHideTimer = undefined;
    cloudPose = undefined;
    landingHandle?.removeAttribute('data-cloud-landing');
    landingHandle = undefined;
    cloudLayer.hidden = true;
    delete cloudLayer.dataset.phase;
    cloud.style.removeProperty('transform');
    cloud.style.removeProperty('opacity');
  }

  function headerBottom() {
    return query('.site-header')?.getBoundingClientRect().bottom || 0;
  }

  function cloudStops(scale) {
    const loadingView = query('.loading-skeleton', main);
    if (!loadingView) return [];

    const edge = 26 * scale + 5;
    const ceiling = headerBottom() + 14 * scale + 6;
    const floor = innerHeight - 14 * scale - 6;

    function pointFromBlock(block) {
      const rect = block.getBoundingClientRect();
      if (rect.width < 24 || rect.height <= 0) return null;
      const inset = Math.min(14, rect.width * .26);
      const point = {
        left: Math.max(edge, rect.left + inset),
        right: Math.min(innerWidth - edge, rect.right - inset),
        y: rect.top - 12 * scale,
      };
      if (point.y < ceiling || point.y > floor || point.left > point.right) return null;
      return point;
    }

    function pointsIn(root, selector = '.skeleton-block') {
      return queryAll(selector, root).map(pointFromBlock).filter(Boolean).sort((a, b) => a.y - b.y);
    }

    function centerStop(points, index) {
      const point = points[Math.max(0, Math.min(points.length - 1, index))];
      return {x: point.left + (point.right - point.left) * .5, y: point.y};
    }

    const reviewLayout = query('.skeleton-review-layout', loadingView);
    const reviewColumns = reviewLayout ? Array.from(reviewLayout.children) : [];
    if (reviewColumns.length >= 2 && innerWidth >= 821) {
      const articlePoints = pointsIn(reviewColumns[0]);
      const notePoints = pointsIn(reviewColumns[1], '.skeleton-note');
      if (articlePoints.length >= 2 && notePoints.length >= 2) {
        return [
          centerStop(articlePoints, 0),
          centerStop(notePoints, 0),
          centerStop(notePoints, notePoints.length - 1),
          centerStop(articlePoints, articlePoints.length - 1),
        ];
      }
    }

    const blocks = pointsIn(loadingView);
    if (blocks.length < 2) return [];
    const levels = [];
    for (const block of blocks) {
      const previous = levels[levels.length - 1];
      if (!previous || block.y - previous.y >= 24) levels.push({y: block.y, blocks: []});
      levels[levels.length - 1].blocks.push(block);
    }
    if (levels.length < 2) return [
      {x: (blocks[0].left + blocks[0].right) * .5, y: blocks[0].y},
      {x: (blocks[blocks.length - 1].left + blocks[blocks.length - 1].right) * .5, y: blocks[blocks.length - 1].y},
    ];

    const upper = levels[0];
    const lowerIndex = Math.max(1, levels.length - 1);
    const lower = levels[lowerIndex];
    const middleY = (upper.y + lower.y) / 2;
    let middle = levels[1];
    for (const level of levels.slice(1, lowerIndex)) {
      if (Math.abs(level.y - middleY) < Math.abs(middle.y - middleY)) middle = level;
    }

    function stopNear(level, desiredX) {
      return level.blocks
        .map(({left, right, y}) => ({x: Math.max(left, Math.min(right, desiredX)), y}))
        .reduce((best, point) => Math.abs(point.x - desiredX) < Math.abs(best.x - desiredX) ? point : best);
    }

    const start = stopNear(upper, innerWidth * (innerWidth < 600 ? .36 : .43));
    const reach = Math.min(178, innerWidth * .32);
    const across = start.x + reach <= innerWidth - edge ? reach : -reach;
    return [start, stopNear(middle, start.x + across), stopNear(lower, start.x + across * .32)];
  }

  function startCloudDrift() {
    if (reduceCloudMotion.matches) return;
    const scale = innerWidth < 600 ? 1.22 : 1.45;
    const stops = cloudStops(scale);
    if (stops.length < 2) return;

    const rests = stops.length === 4 ? [180, 145, 190, 165] : [180, 140, 200];
    const ceiling = headerBottom() + 14 * scale + 6;
    const legs = stops.map((from, index) => {
      const to = stops[(index + 1) % stops.length];
      const dx = to.x - from.x;
      const dy = to.y - from.y;
      const distance = Math.hypot(dx, dy);
      const lift = Math.min(26 + distance * .08, Math.max(12, Math.min(from.y, to.y) - ceiling));
      const flight = 460 + Math.min(195, distance * .95);
      return {from, dx, dy, lift, flight, rest: rests[index], direction: Math.sign(dx)};
    });
    const cycle = legs.reduce((duration, leg) => duration + leg.rest + leg.flight, 0);
    const start = performance.now();
    const initialScroll = scrollY;
    cloudLayer.dataset.phase = 'drift';
    cloudLayer.hidden = false;

    function drift(now) {
      let remaining = Math.max(0, now - start) % cycle;
      let index = 0;
      while (index < legs.length - 1 && remaining >= legs[index].rest + legs[index].flight) {
        remaining -= legs[index].rest + legs[index].flight;
        index += 1;
      }
      const {from, dx, dy, lift, flight, rest, direction} = legs[index];
      const previousDirection = legs[(index + legs.length - 1) % legs.length].direction;
      const travelDirection = direction || previousDirection || lastHorizontalDirection || -1;
      const t = Math.max(0, (remaining - rest) / flight);
      const p = t * t * (3 - 2 * t);
      const speed = 6 * t * (1 - t) / flight;
      drawCloud({
        x: from.x + dx * p,
        y: from.y + dy * p - 4 * lift * p * (1 - p) + initialScroll - scrollY,
        scale,
        direction: remaining < rest * .55 ? previousDirection || travelDirection : travelDirection,
        vx: dx * speed,
        vy: (dy - 4 * lift * (1 - 2 * p)) * speed,
      });
      cloudFrame = requestAnimationFrame(drift);
    }

    drift(start);
  }

  function takeCloudPosition() {
    if (cloudLayer.dataset.phase !== 'drift' || reduceCloudMotion.matches) return null;
    cancelAnimationFrame(cloudFrame);
    cloudFrame = undefined;
    return cloudPose;
  }

  function handlePoint(handle) {
    const rect = handle?.getBoundingClientRect();
    if (!rect?.width || !rect.height) return null;
    return {x: rect.left + rect.width / 2, y: rect.top + rect.height / 2, scale: 1};
  }

  function flyCloud(from) {
    if (!from) {
      hideCloud();
      return;
    }
    const landing = Boolean(landingHandle);
    const duration = landing ? 900 : 790;
    const exit = {
      x: from.direction > 0 ? Math.max(innerWidth, from.x) + 44 : Math.min(0, from.x) - 44,
      y: Math.max(headerBottom() + 24, from.y - 65),
      scale: from.scale * .84,
    };
    const initialTarget = landing ? handlePoint(landingHandle) : exit;
    const targetDx = initialTarget ? initialTarget.x - from.x : 0;
    let horizontalDirection = Math.abs(targetDx) > .35
      ? Math.sign(targetDx)
      : directionValue(from.direction) || rememberedDirection(landingHandle) || lastHorizontalDirection || -1;
    const begin = performance.now();
    let previousTime = begin;
    let previousX = from.x;
    const directionThreshold = .35;
    cloudLayer.dataset.phase = landing ? 'landing' : 'leaving';
    cloudLayer.hidden = false;
    setHandleDirection(landingHandle, horizontalDirection);

    function step(now) {
      const to = landing ? handlePoint(landingHandle) : exit;
      if (!to) {
        landingHandle?.removeAttribute('data-cloud-landing');
        landingHandle = undefined;
        flyCloud(cloudPose || from);
        return;
      }
      const t = Math.min(1, Math.max(0, (now - begin) / duration));
      const progress = t * t * (3 - 2 * t);
      const coast = duration * t * (1 - t) * (1 - t);
      const x = from.x + (to.x - from.x) * progress + (from.vx || 0) * coast;
      const y = from.y + (to.y - from.y) * progress + (from.vy || 0) * coast - 56 * progress * (1 - progress);
      const dx = x - previousX;
      const dt = Math.max(1, now - previousTime);
      if (Math.abs(dx) > directionThreshold) horizontalDirection = Math.sign(dx);
      lastHorizontalDirection = horizontalDirection;
      setHandleDirection(landingHandle, horizontalDirection);
      drawCloud({
        x,
        y,
        scale: from.scale + (to.scale - from.scale) * progress,
        direction: horizontalDirection,
        vx: dx / dt,
        vy: (y - (cloudPose?.y ?? y)) / dt,
        opacity: landing ? 1 : 1 - progress,
      });
      previousX = x;
      previousTime = now;
      if (t < 1) {
        cloudFrame = requestAnimationFrame(step);
        return;
      }
      if (!landing) {
        hideCloud();
        return;
      }
      const settled = handlePoint(landingHandle);
      if (settled) {
        const finalDx = settled.x - previousX;
        if (Math.abs(finalDx) > directionThreshold) horizontalDirection = Math.sign(finalDx);
        lastHorizontalDirection = horizontalDirection;
        setHandleDirection(landingHandle, horizontalDirection);
        drawCloud({x: settled.x, y: settled.y, scale: 1, direction: horizontalDirection, opacity: 1});
      }
      cloudHideTimer = window.setTimeout(() => {
        if (cloudLayer.dataset.phase === 'landing') hideCloud();
      }, 160);
    }

    cloudFrame = requestAnimationFrame(step);
  }

  function finishCloud(from) {
    const handle = query('.review-resize-handle', main);
    bindHandleDirection(handle);
    if (handle && handlePoint(handle)) {
      landingHandle = handle;
      handle.setAttribute('data-cloud-landing', '');
    }
    flyCloud(from);
  }

  function placeholder(style, width) {
    return '<span class="skeleton-block ' + style + '" style="--skeleton-width:' + width + '"></span>';
  }

  function skeletonHeading(label, count) {
    return '<header class="page-head"><h1>' + label + '</h1><span class="head-count">' + count + '</span></header>';
  }

  function skeletonMarkup(url) {
    if (url.pathname === '/libraries') {
      const tiles = Array.from({length: 15}, (_, index) => '<div class="library-tile"><span class="skeleton-block skeleton-square" style="--skeleton-width:3rem"></span>' +
        placeholder('skeleton-label', index % 3 === 0 ? '5rem' : '4rem') + placeholder('skeleton-text', index % 2 ? '76%' : '62%') + '</div>').join('');
      return '<section class="libraries-view loading-skeleton"><header class="page-head"><h1>\u77e5\u8bc6\u5e93</h1><span class="head-count">15 \u4e2a\u5e93</span></header><div class="library-grid">' + tiles + '</div></section>';
    }

    if (url.pathname.startsWith('/libraries/')) {
      return '<section class="library-detail loading-skeleton"><header class="detail-head skeleton-detail-heading">' +
        placeholder('skeleton-title', '11rem') + placeholder('skeleton-text', '18rem') + '</header><div class="skeleton-profile">' +
        placeholder('skeleton-label', '8rem') + placeholder('skeleton-text', '88%') + placeholder('skeleton-text', '74%') +
        placeholder('skeleton-text', '63%') + placeholder('skeleton-text', '80%') + '</div></section>';
    }

    if (url.pathname.startsWith('/docs/')) {
      const readerLines = ['84%', '71%', '92%', '58%', '78%', '66%', '88%'];
      const noteLines = ['100%', '100%', '100%'];
      return '<section class="review-view loading-skeleton"><header class="skeleton-detail-heading">' +
        placeholder('skeleton-title', 'min(78%, 54rem)') + placeholder('skeleton-text', '13rem') +
        '</header><div class="skeleton-review-layout"><div><h2>\u6587\u7ae0\u6b63\u6587</h2>' +
        readerLines.map(width => placeholder('skeleton-text', width)).join('') +
        '</div><div><h2>\u6ce8\u91ca\u8bcd</h2>' + noteLines.map(width => placeholder('skeleton-note', width)).join('') +
        '</div></div></section>';
    }

    const rows = Array.from({length: 4}, (_, index) => '<div class="skeleton-article"><div class="skeleton-article-meta">' +
      placeholder('skeleton-square', '3rem') + '<div>' + placeholder('skeleton-label', index % 2 ? '5rem' : '4rem') +
      placeholder('skeleton-text', '8rem') + '</div></div>' + placeholder('skeleton-title', index % 2 ? '78%' : '62%') +
      placeholder('skeleton-text', '76%') + '</div>').join('');
    return '<section class="queue-view loading-skeleton">' + skeletonHeading('\u6587\u7ae0\u961f\u5217', '\u52a0\u8f7d\u4e2d') +
      '<div class="skeleton-filters">' + placeholder('skeleton-filter', '5rem') + placeholder('skeleton-filter', '5rem') +
      placeholder('skeleton-filter', '5rem') + '</div><div class="skeleton-articles">' + rows + '</div></section>';
  }

  function showSkeleton(url) {
    main.innerHTML = skeletonMarkup(url);
    main.setAttribute('aria-busy', 'true');
    document.documentElement.dataset.navLoading = 'true';
    window.scrollTo(0, 0);
    startCloudDrift();
  }

  window.krStartFormReloadLoading = () => {
    if (!main || !document.body.contains(main)) return;
    stopPage();
    showSkeleton(new URL(location.href));
  };

  function finishLoading() {
    main.removeAttribute('aria-busy');
    document.documentElement.removeAttribute('data-nav-loading');
  }

  function stopPage() {
    controller?.abort();
    window.clearTimeout(window.krProgressTimer);
    window.krProgressController?.abort();
    document.removeEventListener('visibilitychange', window.krProgressVisibility);
    delete window.krProgressVisibility;
    delete window.krProgressController;
    hideCloud();
    document.documentElement.removeAttribute('data-nav-loading');
  }

  function activate(url) {
    document.querySelectorAll('.main-nav a').forEach(link => {
      link.removeAttribute('aria-current');
      const path = new URL(link.href, location.href).pathname;
      const current = url.pathname === '/' ? '/' : path;
      if (path === current || (path === '/' && url.pathname.startsWith('/docs/'))) {
        link.setAttribute('aria-current', 'page');
      }
    });
  }

  async function loadPage(url, push = true) {
    if (navigating) return;
    navigating = true;
    const draft = window.krDraft;
    if (draft?.dirty()) {
      draft.terms.inert = true;
      if (!await draft.flush()) {
        draft.terms.inert = false;
        navigating = false;
        return;
      }
    }
    window.krDraft = null;
    stopPage();
    showSkeleton(url);
    controller = new AbortController();
    try {
      const response = await fetch(url.href, {
        headers: {'X-Requested-With': 'fetch'},
        signal: controller.signal,
      });
      if (!response.ok) throw new Error('HTTP ' + response.status);
      const text = await response.text();
      const parsed = new DOMParser().parseFromString(text, 'text/html');
      const next = parsed.getElementById('main');
      if (!next) throw new Error('椤甸潰涓讳綋缂哄け');

      const from = takeCloudPosition();
      main.replaceWith(next);
      main = next;
      document.title = parsed.title;
      activate(url);
      if (push) history.pushState({}, '', url.href);
      finishLoading();

      pageScript?.remove();
      pageScript = document.createElement('script');
      pageScript.src = '/static/kr-bauhaus-20261118/interface.js?v=' + scriptVersion;
      pageScript.async = false;
      document.body.append(pageScript);
      // The page script initializes independently. Do not hold the navigation
      // transition on a second static request over the public HTTPS route.
      finishCloud(from);
    } catch (error) {
      if (error.name !== 'AbortError') location.assign(url.href);
    } finally {
      navigating = false;
    }
  }

  document.addEventListener('click', event => {
    if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const link = event.target.closest('a[href]');
    if (!link || link.target || link.hasAttribute('download')) return;
    const url = new URL(link.href, location.href);
    if (url.origin !== location.origin || !['http:', 'https:'].includes(url.protocol)) return;
    if (url.pathname === location.pathname && url.search === location.search && url.hash) return;
    if (url.pathname === '/sw.js') return;
    event.preventDefault();
    loadPage(url);
  });

  window.krLoadPage = loadPage;
  window.addEventListener('popstate', () => loadPage(new URL(location.href), false));
  reduceCloudMotion.addEventListener('change', () => { if (reduceCloudMotion.matches) hideCloud(); });
})();
