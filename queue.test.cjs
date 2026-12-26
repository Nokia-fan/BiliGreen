// Run offline with node --test queue.test.cjs. All requests are simulated.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const source = readFileSync(join(__dirname, 'ui.go'), 'utf8');
const filterTasks = Function('return ' + source.match(/function filterTasks\([\s\S]*?\n}/)[0])();

test('queue counts stay global across title, part and status filters', () => {
  const tasks = [
    { name: 'Demo', status: '排队中' },
    { name: 'Intro', status: '排队重试中' },
    { name: 'Demo', status: '完成（1080P）' },
    { name: 'Intro', status: '下载完成，正在处理收藏夹' },
    { name: 'Intro', status: '下载完成（收藏夹处理失败）', error: '出错', playable: true },
    { name: 'Demo', status: '失败', part_info: 'P2/3 · 第二章' }
  ];
  const counts = { all: 6, queued: 2, active: 1, done: 1, failed: 2 };
  assert.deepEqual(filterTasks(tasks, 'failed', ' dEMO '), { counts, visible: [tasks[5]] });
  assert.deepEqual(filterTasks(tasks, 'all', '第二章').visible, [tasks[5]]);
  assert.deepEqual(filterTasks(tasks, 'done', 'Intro').visible, []);
  assert.deepEqual(filterTasks(tasks, 'all', '').visible, tasks);
  assert.equal(filterTasks([], 'all', '').counts.all, 0);
});

test('retry waits for a fresh snapshot and stale success cannot hide a newer failure', async () => {
  const requests = [];
  const send = path => new Promise((resolve, reject) => requests.push({ path, resolve, reject }));
  const error = {};
  const state = source.slice(source.indexOf("let taskState="), source.indexOf('function renderTasks()'));
  const refresh = source.match(/async function refreshTasks\([\s\S]*?\n}/)[0];
  const retry = source.match(/async function retryTask\([\s\S]*?\n}/)[0];
  const queue = Function('req', 'post', '$', 'renderTasks', 'alert',
    state + refresh + retry + '\nreturn {refreshTasks, retryTask, pendingRetries}'
  )(send, send, () => error, () => {}, () => {});
  const sample = [{ id: '1', name: 'Demo', status: '失败' }];
  const submitted = queue.retryTask('1');
  const poll = queue.refreshTasks();
  requests.pop().resolve(sample);
  await poll;
  await queue.retryTask('1');
  assert.deepEqual(requests.map(r => r.path), ['/api/tasks/retry?id=1']);
  const stale = queue.refreshTasks();
  requests.shift().resolve({});
  await Promise.resolve();
  requests.pop().reject(Error('offline'));
  await submitted;
  assert.match(error.textContent, /刷新失败/);
  requests.shift().resolve([]);
  await stale;
  assert.match(error.textContent, /刷新失败/);
  assert.ok(queue.pendingRetries.has('1'));
  const recovery = queue.refreshTasks();
  requests.shift().resolve(sample);
  await recovery;
  assert.equal(error.textContent, '');
  assert.equal(queue.pendingRetries.size, 0);
  const rejected = queue.retryTask('1');
  requests.shift().reject(Error('rejected'));
  await rejected;
  assert.equal(queue.pendingRetries.size, 0);
});
