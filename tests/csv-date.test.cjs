const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const source = fs.readFileSync(require('node:path').join(__dirname, '../templates/finance_import_csv.html'), 'utf8');

test('CSV dates respect calendar boundaries, selected format and bank timestamps', () => {
  const parse = vm.runInNewContext(source.slice(source.indexOf('function parseDate('),
    source.indexOf('function parseAmount(')) + '\nparseDate');
  for (const raw of ['29.02.1900', '2023-02-29', '31/04/2024', '00-10-2024',
    '2024-13-01', '2024-00-12', '2024-02-290', '01.02.20255', '2024-01-02oops', '']) {
    assert.equal(parse(raw, 'auto'), null, raw);
  }
  assert.equal(parse('29.02.2000 12:45', 'auto'), '2000-02-29');
  assert.equal(parse('2024-2-29T12:30:45.000Z', 'auto'), '2024-02-29');
  assert.equal(parse('02/29/2024', 'DD/MM/YYYY'), null);
  assert.equal(parse('02/29/2024', 'MM/DD/YYYY'), '2024-02-29');
  assert.equal(parse('1-2-2025', 'DD-MM-YYYY'), '2025-02-01');
});

test('CSV preview waits for each date decision and ignores stale responses', async () => {
  const elements = new Map();
  function element() {
    return {
      style: {}, value: 'auto', children: [],
      set id(id) { elements.set(id, this); },
      addEventListener(event, fn) { this[event] = fn; },
      append(...children) { this.children.push(...children); },
      appendChild(child) { this.append(child); },
      replaceChildren() { this.children = []; },
      focus() {}, scrollIntoView() {}, querySelectorAll() { return []; }
    };
  }
  function get(id) {
    if (!elements.has(id)) elements.set(id, element());
    return elements.get(id);
  }
  const requests = [];
  const script = source.slice(source.indexOf('var COL_ROLES'), source.indexOf('})();'));
  vm.runInNewContext(script, {
    document: {getElementById: get, createElement: element},
    fetch(url, opts) {
      requests.push(JSON.parse(opts.body));
      return Promise.resolve({ok: true, json: async () => ({items: []})});
    },
    allAccounts: []
  });
  get('csvi-source').value = '1';
  get('csvi-header').checked = true;
  get('csvi-sep').value = ';';
  get('csvi-text').value = 'Дата;Сумма;Описание\n2024-01-01;5;"one\ntwo"\n31.04.2024;10;bad\n;15;empty';
  get('csvi-parse-btn').click();
  const preview = get('csvi-preview-btn');
  preview.click();
  const rows = get('csvi-date-list').children;
  assert.equal(rows.length, 2);
  assert.match(rows[0].children[0].textContent, /Строка 4.*31\.04\.2024/);
  assert.match(rows[1].children[0].textContent, /Строка 5.*пустая дата/);
  const input = get('csvi-date-1');
  input.value = '2024-04-30';
  input.input();
  preview.click();
  assert.equal(requests.length, 0);
  const skip = rows[1].children[1].children[0];
  skip.checked = true;
  skip.change();
  preview.click();
  assert.deepEqual(requests[0].rows.map(row => row.date), ['2024-01-01', '2024-04-30']);
  input.value = '2024-04-29';
  input.input();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(get('csvi-step3').style.display, 'none');
  preview.click();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(get('csvi-step3').style.display, '');
  assert.match(get('csvi-stats').innerHTML, /Пропущено вручную<\/b> 1/);
  get('csvi-date-fmt').change();
  assert.equal(get('csvi-date-list').children.length, 0);
  assert.equal(get('csvi-step3').style.display, 'none');
});
