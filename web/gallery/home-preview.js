import { formatDateTime, formatList, formatNumber, msg } from './messages.js';

// A semantic approximation of an inert server projection. Never render raw
// source, bind a URL, or pass through a write reference from this page.
function node(tag, text, className) {
  const element = document.createElement(tag);
  if (text != null) element.textContent = text;
  if (className) element.className = className;
  return element;
}

function control(spec, simulated, row) {
  const button = node('button', row ?? spec.label, 'btn home-trial');
  button.type = 'button';
  button.disabled = simulated || !Number.isInteger(spec.preview) || spec.preview < 1 || !!spec.action_ref;
  if (!button.disabled) button.dataset.preview = String(spec.preview);
  if (spec.op === 'setBoolean') {
    button.setAttribute('aria-pressed', String(spec.checked));
    button.prepend(node('span', spec.checked ? '✓' : '○'));
  }
  return button;
}

function chart(item) {
  const points = item.points;
  const figure = node('figure', null, 'home-chart');
  const label = [item.description, formatList(points.map(n => formatNumber(n)), 'unit'), item.unit].filter(Boolean).join(' ');
  figure.append(node('figcaption', label, 'sr-only'));
  const low = Math.min(0, ...points), high = Math.max(0, ...points);
  const y = n => 48 - 46 * (n - low) / (high - low || 1);
  const step = 160 / points.length;
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('viewBox', '0 0 160 50');
  const path = document.createElementNS(svg.namespaceURI, 'path');
  const line = item.style === 'line' && points.length > 1;
  if (line) {
    path.setAttribute('fill', 'none');
    path.setAttribute('stroke', 'currentColor');
    path.setAttribute('stroke-width', '1.8');
  } else path.setAttribute('fill', 'currentColor');
  path.setAttribute('d', points.map((point, i) => {
    if (line) return (i ? 'L' : 'M') + ((i + 0.5) * step) + ' ' + y(point);
    return 'M' + ((i + 0.1) * step) + ' ' + y(0) + 'v' + (y(point) - y(0) || -1) + 'h' + step * 0.8 + 'V' + y(0) + 'Z';
  }).join(' '));
  svg.append(path);
  figure.append(svg);
  return figure;
}

function component(item, simulated, repeated = false) {
  switch (item.kind) {
    case 'stack': {
      const stack = node('div', null, item.axis === 'horizontal' ? 'home-inline' : 'home-stack');
      for (const child of item.children) {
        const duplicate = child.kind === 'progress' && item.children.some(
          other => other.kind === 'metric' && other.number === child.number && other.total === child.total);
        stack.append(component(child, simulated, duplicate));
      }
      return stack;
    }
    case 'space': return node('div', null, 'home-space');
    case 'text': return node(item.emphasis === 'strong' ? 'strong' : 'span', item.text, item.emphasis === 'secondary' ? 'muted text-sm' : '');
    case 'symbol': return node('span', item.description || item.symbol);
    case 'countdown':
    case 'date': return node('time', item.text);
    case 'metric': {
      const digits = item.digits ?? 0;
      const number = formatNumber(item.number, { minimumFractionDigits: digits, maximumFractionDigits: digits });
      const metric = node('p', null, 'home-metric');
      metric.append(node('strong', number));
      if (item.total) metric.append(' / ' + formatNumber(item.total));
      if (item.unit) metric.append((item.unit === '%' ? '' : ' ') + item.unit);
      return metric;
    }
    case 'chart': return chart(item);
    case 'progress': {
      const amount = msg('home.preview.progress', { number: formatNumber(item.number), total: formatNumber(item.total) });
      const progress = node('progress');
      progress.max = item.total;
      progress.value = item.number;
      progress.setAttribute('aria-label', amount);
      const group = node('div', null, 'home-progress');
      if (item.style === 'ring') {
        const ratio = Math.min(1, Math.max(0, item.number / item.total));
        const ring = node('span', formatNumber(ratio, { style: 'percent' }), 'home-ring');
        ring.style.setProperty('--complete', (100 * ratio) + '%');
        ring.setAttribute('aria-hidden', 'true');
        progress.className = 'sr-only';
        group.append(ring);
      }
      if (!repeated) group.append(node('span', amount));
      group.append(progress);
      return group;
    }
    case 'list': {
      const list = node('ul');
      for (const row of item.rows) {
        const li = node('li');
        if (row.control) li.append(control(row.control, simulated, row.text));
        else li.textContent = (row.checked ? '✓ ' : '') + row.text;
        list.append(li);
      }
      return list;
    }
    case 'toggle':
    case 'button': return control(item.control, simulated);
    default: throw new Error(msg('home.preview.unknownComponent'));
  }
}

export function drawPreview(target, value, size, simulated = false) {
  target.dataset.size = size;
  target.replaceChildren();
  if (!value) {
    target.textContent = msg('home.preview.empty');
    return;
  }
  if (value.schema !== 1 || (value.status !== 'repair' && !Array.isArray(value.layouts?.[size]))) throw new Error(msg('home.preview.newerSchema'));
  const content = [node('strong', value.title, 'home-tile-title')];
  if (value.status === 'repair') content.push(node('p', msg('home.preview.repair')));
  else if (!value.layouts[size].length) content.push(node('p', value.empty));
  else for (const item of value.layouts[size]) content.push(component(item, simulated));
  if (value.source) {
    const { failed, last_success, multiple } = value.source;
    if (failed) content.push(node('strong', msg('home.preview.refreshFailed')));
    const time = last_success ? formatDateTime(new Date(last_success * 1000)) : '';
    const when = last_success ? msg(multiple ? 'home.preview.oldestRefresh' : 'home.preview.lastRefresh', { time }) :
      msg(multiple ? 'home.preview.waitingSources' : 'home.preview.noRefresh');
    content.push(node('small', when, 'muted'));
  } else if (value.state_updated > 0) {
    content.push(node('small', msg('home.preview.dataSaved', { time: formatDateTime(new Date(value.state_updated * 1000)) }), 'muted'));
  }
  target.replaceChildren(...content);
}

export function drawAccess(target, access) {
  target.replaceChildren();
  for (const [label, rules] of [[msg('home.preview.reads'), access.reads], [msg('home.preview.writes'), access.writes]]) {
    target.append(node('h4', label));
    if (!rules.length) target.append(node('p', msg('home.preview.noRules')));
    for (const rule of rules) target.append(node('code', rule));
  }
}
