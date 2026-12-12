const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const source = fs.readFileSync(require('node:path').join(__dirname, '../templates/finance_import_csv.html'), 'utf8');
const start = source.indexOf('function parseAmount(');
const end = source.indexOf('// ── Шаг 2', start);
const parseAmount = vm.runInNewContext('(' + source.slice(start, end).trim() + ')');
test('CSV keeps decimal input unchanged instead of rounding to cents', () => {
 assert.equal(parseAmount('0,00000001', 'auto', true), '0.00000001');
 assert.equal(parseAmount('90 071 992,54740991', 'auto', true), '90071992.54740991');
 assert.equal(parseAmount('-1.23456789', '.', true), '-1.23456789');
 assert.equal(parseAmount('0.00000001', '.'), 0.00000001);
 assert.ok(Number.isNaN(parseAmount('1-2', '.', true)));
});

test('CSV validates signs, currency symbols and thousands groups before conversion', () => {
  for (const [input, sep, expected] of [
    ['(1,234.56)', 'auto', '-1234.56'],
    ['(€ 1.234,56)', 'auto', '-1234.56'],
    ['−1\u202f234\u00a0567,89 ₽', 'auto', '-1234567.89'],
    ['1.234.567', 'auto', '1234567'],
    ['1,234,567', '.', '1234567'],
    ['1.234', ',', '1234'],
    ['1,234', 'auto', '1.234'],
    ['+.25', '.', '+0.25'],
  ]) {
    assert.equal(parseAmount(input, sep, true), expected, input);
  }
  for (const input of ['1e3', '1O0,00', '12,34,56', '1.23.456', '1,23.45',
    '12 34', '1 234,567.89', '1₽2', '(-10)', '(10', '10)', '$1€', '10-', '1.2.3', '']) {
    assert.ok(Number.isNaN(parseAmount(input, 'auto', true)), input);
  }
  assert.ok(Number.isNaN(parseAmount('12,34', '.', true)));
  assert.ok(Number.isNaN(parseAmount('12.34', ',', true)));
});

function preview(columnRoles, parsedRows, invert = false) {
  const script = source.slice(source.indexOf('function parseDate('),
    source.indexOf("$('csvi-preview-btn').addEventListener"));
  return vm.runInNewContext(script + '\nbuildRowsForPreview()', {
    columnRoles, parsedRows, hasHeader: true, headerRow: columnRoles,
    $: () => ({ value: 'auto', checked: invert }),
  });
}

test('CSV reports the original record number and never falls back to another column on bad input', () => {
  const day = '2026-09-05';
  const single = ['date', 'amount'];
  const pair = ['date', 'amount_debit', 'amount_credit'];
  assert.match(preview(single, [[day, '5'], [day, '1e3']]).error, /Строка 3/);
  assert.match(preview(single, [[day, '12', '34']]).error, /Лишние колонки/);
  assert.match(preview(pair, [[day, '12,34,56', '25']]).error, /Строка 2/);
  assert.match(preview(pair, [[day, '2', '3']]).error, /Строка 2/);
  assert.equal(preview(pair, [[day, '', '90 071 992,54740991']]).rows[0].amount_exact, '-90071992.54740991');
  assert.equal(preview(single, [[day, '(1,234.56)']], true).rows[0].amount_exact, '1234.56');
});
