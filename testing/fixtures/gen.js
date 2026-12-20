// Generates the sanitized scenario fixtures for the integration harness.
// Run:  node gen.js
// Output (in this directory):
//   long-thread.jsonl   — ~40 turns, 300+ messages, tool runs + code blocks + math, ends idle
//   short-idle.jsonl    — 3 short turns, ends idle
//   no-turn-end.jsonl   — replay ends mid-turn (no turn_complete); server reports idle (stale mtime)
//   streaming.jsonl     — replay ends with an in-progress tool; busy, then streams
//   streaming-live.jsonl— the live tail streamed after streaming.jsonl
//
// The message shapes mirror a real acp-multiplex replay (captured read-only
// from the dev instance): acp-multiplex/meta, a result carrying agentInfo +
// sessionId + cwd, available_commands_update, session_info_update, then the
// session/update notifications user_message_chunk / agent_message_chunk /
// tool_call / tool_call_update / turn_complete.
const fs = require('fs');
const path = require('path');

const hex = n => 'local-' + String(n).padStart(60, '0');
// Distinct session id per fixture (matches /^local-[0-9a-f]+$/).
let SID = hex(1);
const CWD = '/home/dimitril/src/acp-mobile';

const meta = name => ({ jsonrpc: '2.0', method: 'acp-multiplex/meta', params: { name } });
const initResult = () => ({
  id: 1, jsonrpc: '2.0',
  result: {
    agentInfo: { name: 'hermes-agent', version: '0.23.5', title: 'Hermes' },
    protocolVersion: 1,
    agentCapabilities: { loadSession: true, promptCapabilities: { image: true } },
    authMethods: [],
    sessionId: SID, cwd: CWD,
    _meta: {}, configOptions: [], models: [],
    modes: { availableModes: [], currentModeId: null },
  },
});
const commands = () => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    availableCommands: [
      { name: 'help', description: 'List available commands' },
      { name: 'model', description: 'Show current model' },
      { name: 'context', description: 'Show context usage' },
      { name: 'steer', description: 'Inject guidance into the running turn' },
    ],
    sessionUpdate: 'available_commands_update',
  } },
});
const info = title => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    title, updatedAt: '2026-12-20T00:00:00.000000+00:00', sessionUpdate: 'session_info_update',
  } },
});
const user = text => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    content: { type: 'text', text }, sessionUpdate: 'user_message_chunk',
  } },
});
const agent = text => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    content: { type: 'text', text }, sessionUpdate: 'agent_message_chunk',
  } },
});
const toolCall = (id, kind, title, locations) => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    kind, title, toolCallId: id, locations: locations || [], sessionUpdate: 'tool_call',
  } },
});
const toolUpdate = (id, kind, title, text, status) => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    content: [{ content: { type: 'text', text }, type: 'content' }],
    kind, title, toolCallId: id, status: status || 'completed', sessionUpdate: 'tool_call_update',
  } },
});
const turnEnd = () => ({
  jsonrpc: '2.0', method: 'session/update', params: { sessionId: SID, update: {
    sessionUpdate: 'turn_complete', stopReason: 'end_turn',
  } },
});

const W = msgs => msgs.map(m => JSON.stringify(m)).join('\n') + '\n';

function header(title, name) {
  return [meta(name), initResult(), commands(), info(title)];
}

function turn(i, opts = {}) {
  const msgs = [];
  msgs.push(user('Request ' + i + ': please work through step ' + i + ' for the test thread.'));
  let reply = 'Reply ' + i + ': analysis for step ' + i + '.';
  if (opts.code) {
    reply += '\n\nHere is a code block:\n\n```go\n// snippet ' + i + '\nfunc main() {\n\tfmt.Println("hello ' + i + '")\n}\n```';
  }
  if (opts.math) {
    reply += '\n\nInline math for step ' + i + ': \\(R_0 = ' + i + '.5\\), and \\(\\beta \\approx ' + i + '.1\\).';
  }
  msgs.push(agent(reply));
  msgs.push(toolCall('toolu_' + i + '_a', 'read', 'read_file: main.go', [{ path: CWD + '/main.go' }]));
  msgs.push(toolUpdate('toolu_' + i + '_a', 'read', 'read_file: main.go', '1|// main.go\n2|package main\n3|func main() { }\n4|\n', 'completed'));
  msgs.push(toolCall('toolu_' + i + '_b', 'execute', 'bash: go build', []));
  msgs.push(toolUpdate('toolu_' + i + '_b', 'execute', 'bash: go build', 'ok (0.4s)\n', 'completed'));
  msgs.push(turnEnd());
  return msgs;
}

// --- long-thread: 45 turns, ~315 session/update messages, ends idle.
{
  const msgs = header('Long test thread', 'Hermes Agent @ acp-mobile');
  for (let i = 1; i <= 45; i++) msgs.push(...turn(i, { code: i % 3 === 0, math: i % 4 === 0 }));
  fs.writeFileSync(path.join(__dirname, 'long-thread.jsonl'), W(msgs));
}

// --- short-idle: 3 short turns, ends idle.
{
  SID = hex(2);
  const msgs = header('Short idle thread', 'Hermes Agent @ short');
  for (let i = 1; i <= 3; i++) {
    msgs.push(user('Short request ' + i + '.'));
    msgs.push(agent('Short reply ' + i + '.'));
    msgs.push(turnEnd());
  }
  fs.writeFileSync(path.join(__dirname, 'short-idle.jsonl'), W(msgs));
}

// --- no-turn-end: replay ends mid-turn (agent message, no turn_complete).
{
  SID = hex(3);
  const msgs = header('Looks busy thread', 'Hermes Agent @ idle-but-busy');
  msgs.push(user('Do a long task.'));
  msgs.push(agent('Working on it now: I am mid-turn with no completion marker yet.'));
  fs.writeFileSync(path.join(__dirname, 'no-turn-end.jsonl'), W(msgs));
}

// --- streaming: a working thread — a dozen completed turns, then a turn left
// in progress (replay ends with an in-progress tool, so the server reports
// working), then the live tail streams on a timer.
{
  SID = hex(4);
  const msgs = header('Working thread', 'Hermes Agent @ streaming');
  for (let i = 1; i <= 12; i++) {
    msgs.push(user('Build step ' + i + '.'));
    msgs.push(agent('Build step ' + i + ' result: ok.'));
    msgs.push(toolCall('toolu_s' + i, 'execute', 'bash: build step ' + i, []));
    msgs.push(toolUpdate('toolu_s' + i, 'execute', 'bash: build step ' + i, 'ok\n', 'completed'));
    msgs.push(turnEnd());
  }
  msgs.push(user('Run the long streaming build.'));
  msgs.push(agent('Starting the build.'));
  msgs.push(toolCall('toolu_stream', 'execute', 'bash: long build', []));
  fs.writeFileSync(path.join(__dirname, 'streaming.jsonl'), W(msgs));

  const tail = [
    toolUpdate('toolu_stream', 'execute', 'bash: long build', 'compiling…\nlinked ok (2.1s)\n', 'completed'),
    agent('Build finished cleanly.'),
    agent('Running tests: test 1 of 8 passed.'),
    agent('Running tests: test 2 of 8 passed.'),
    agent('Running tests: test 3 of 8 passed.'),
    agent('Running tests: test 4 of 8 passed.'),
    agent('Running tests: test 5 of 8 passed.'),
    agent('Running tests: test 6 of 8 passed.'),
    agent('Running tests: test 7 of 8 passed.'),
    agent('Running tests: test 8 of 8 passed.'),
    agent('All tests green. Publishing artifact.'),
    agent('Stream update: coverage report at 82%.'),
    agent('Done with the streaming run.'),
    turnEnd(),
  ];
  fs.writeFileSync(path.join(__dirname, 'streaming-live.jsonl'), W(tail));
}

console.log('wrote fixtures to', __dirname);
