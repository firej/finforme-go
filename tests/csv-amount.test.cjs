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

function csvPreviewHelpers(accounts) {
  const script = source.slice(source.indexOf('function preparePreviewItem('), source.indexOf('function renderPreviewStats('));
  return vm.runInNewContext(script + '\n({preparePreviewItem, previewAccounts, rowsToSave, changePreviewAccount})', {allAccounts: accounts});
}

test('CSV only skips matched transactions or errors, keeping possible duplicates for review', () => {
  const {preparePreviewItem, rowsToSave} = csvPreviewHelpers([]);
  const items = [
    {description:'Café', possible_duplicate:true, other_account_id:2},
    {description:'Bus', possible_duplicate:true, other_account_id:4},
    {description:'Matched', is_duplicate:true, existing_tx_id:1, other_account_id:2},
    {description:'Invalid', error:'date'}
  ].map(preparePreviewItem);
  assert.deepEqual(rowsToSave(items).map(it => it.description), ['Café', 'Bus']);
  items[2].skip = false;
  items[3].skip = false;
  assert.equal(rowsToSave(items).length, 3);
});

test('CSV previews keep the prospective imbalance account local to each currency and save the chosen account', () => {
  const accounts = [{id:1,commodity_id:1}, {id:2,commodity_id:1}, {id:3,commodity_id:2}];
  const {preparePreviewItem, previewAccounts, rowsToSave} = csvPreviewHelpers(accounts);
  const options = (source, currency, id = 0) => previewAccounts({
    source_account_id:source,source_commodity_id:source === 3 ? 2 : 1,
    source_currency:currency,imbalance_account_id:id,imbalance_account_nm:'Дисбаланс-'+currency
  });
  assert.equal(options(1,'RUB').at(-1).name,'Дисбаланс-RUB');
  assert.equal(options(3,'USD').at(-1).name,'Дисбаланс-USD');
  assert.equal(options(1,'RUB',2).length,1);
  assert.equal(accounts.length,3);
  const item = preparePreviewItem({other_account_id:0, use_imbalance:true, amount_exact:'-0.00000001'});
  assert.equal(rowsToSave([item])[0].use_imbalance,true);
  item.other_account_id = 2;
  const [saved] = rowsToSave([item]);
  assert.equal(saved.use_imbalance,false);
  assert.equal(saved.other_account_id,2);
  assert.equal(saved.amount_exact,'-0.00000001');
});

test('Changing the matched account reclassifies a duplicate before bulk skipping', () => {
  const {preparePreviewItem, changePreviewAccount, rowsToSave} = csvPreviewHelpers([]);
  const item = preparePreviewItem({other_account_id:2, is_duplicate:true, existing_tx_id:5});
  changePreviewAccount(item, 4);
  assert.equal(item.is_duplicate, false);
  assert.equal(item.possible_duplicate, true);
  assert.equal(rowsToSave([item])[0].other_account_id, 4);
  changePreviewAccount(item, 2);
  assert.equal(item.is_duplicate, true);
  assert.equal(rowsToSave([item]).length, 0);
});

test('CSV sends the counterparty account separately from the description', () => {
  const infer = vm.runInNewContext(source.slice(source.indexOf('function inferRole('),
    source.indexOf('function showError(')) + '\ninferRole');
  const roles = ['Дата', 'Сумма', 'Контрагент', 'Счёт (контрагент)'].map(h => infer(h, ''));
  assert.deepEqual(roles, ['date', 'amount', 'description', 'account']);
  const [row] = preview(roles, [['2026-09-05', '-100', 'Кафе', ' Расходы:Еда ']]).rows;
  assert.equal(row.account, 'Расходы:Еда');
  assert.equal(row.description, 'Кафе');
});

test('CSV unresolved names cannot become imbalance entries without an explicit selection', () => {
  const {preparePreviewItem, changePreviewAccount, rowsToSave} = csvPreviewHelpers([]);
  const item = preparePreviewItem({other_account_id:0, account_issue:'Несколько счетов', possible_duplicate:true});
  assert.equal(item.skip, false);
  assert.equal(rowsToSave([item]).length, 0);
  changePreviewAccount(item, 7);
  assert.equal(rowsToSave([item])[0].other_account_id, 7);
  assert.equal(rowsToSave([item])[0].use_imbalance, false);
  changePreviewAccount(item, 0);
  assert.equal(rowsToSave([item])[0].use_imbalance, true);
});
