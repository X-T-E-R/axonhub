import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, extname, join, resolve } from 'node:path';
import test from 'node:test';

const sourceRoot = resolve(import.meta.dirname, '../..');
const frontendRoot = resolve(sourceRoot, '..');
const nativeRequire = createRequire(join(frontendRoot, 'package.json'));
const ts = nativeRequire('typescript');
const moduleCache = new Map();

function withSourceExtension(path) {
  if (existsSync(path) && ['.ts', '.tsx'].includes(extname(path))) return path;
  for (const extension of ['.ts', '.tsx']) {
    if (existsSync(path + extension)) return path + extension;
  }
  for (const extension of ['.ts', '.tsx']) {
    const index = join(path, 'index' + extension);
    if (existsSync(index)) return index;
  }
  throw new Error(`Cannot resolve local TypeScript module: ${path}`);
}

function resolveLocal(fromFile, request) {
  return withSourceExtension(request.startsWith('@/') ? join(sourceRoot, request.slice(2)) : resolve(dirname(fromFile), request));
}

// This is intentionally the same in-memory TypeScript loader shape as the existing
// frontend/src/features/native-decisions.test.mjs. It emits no bundle and writes no generated file.
function load(relativeOrAbsolutePath) {
  const path = withSourceExtension(
    relativeOrAbsolutePath.startsWith('/') || /^[A-Za-z]:[\\/]/.test(relativeOrAbsolutePath)
      ? relativeOrAbsolutePath
      : join(sourceRoot, relativeOrAbsolutePath)
  );
  if (moduleCache.has(path)) return moduleCache.get(path).exports;

  const source = readFileSync(path, 'utf8');
  const output = ts.transpileModule(source, {
    compilerOptions: {
      jsx: ts.JsxEmit.ReactJSX,
      module: ts.ModuleKind.CommonJS,
      moduleResolution: ts.ModuleResolutionKind.NodeJs,
      target: ts.ScriptTarget.ES2023,
      esModuleInterop: true,
    },
    fileName: path,
  });
  const module = { exports: {} };
  moduleCache.set(path, module);
  const localRequire = (request) => {
    if (request.startsWith('@/') || request.startsWith('.')) return load(resolveLocal(path, request));
    return nativeRequire(request);
  };
  new Function('require', 'module', 'exports', output.outputText)(localRequire, module, module.exports);
  return module.exports;
}

const React = nativeRequire('react');
const { renderToStaticMarkup } = nativeRequire('react-dom/server');

// Keep the real CodeBlock/CodeBlockCopyButton implementation, but observe the
// props that PortalMarkdown sends into it. This makes the language assertion
// exercise the production markdown parser and avoids reimplementing its lookup.
const buttonModule = load('components/ui/button.tsx');
const originalButton = buttonModule.Button;
let observedButtonProps;
buttonModule.Button = (props) => {
  observedButtonProps = props;
  return originalButton(props);
};
const codeBlockModule = load('components/ai-elements/code-block.tsx');
const originalCodeBlock = codeBlockModule.CodeBlock;
const observedCodeBlocks = [];
codeBlockModule.CodeBlock = (props) => {
  observedCodeBlocks.push(props);
  return React.createElement(originalCodeBlock, props);
};

const { PortalMarkdown, safePortalURL } = load('features/portal/markdown.tsx');
const { accessTemplates } = load('features/portal/templates.ts');
const { highlightCode } = codeBlockModule;
const quickStartSource = readFileSync(join(sourceRoot, 'features/portal/quick-start.tsx'), 'utf8');
const portalKeysPath = join(sourceRoot, 'features/portal/keys.tsx');
const portalKeysSource = readFileSync(portalKeysPath, 'utf8');

function renderMarkdown(markdown) {
  return renderToStaticMarkup(React.createElement(PortalMarkdown, { children: markdown }));
}

function ids(model) {
  return accessTemplates(model).map((template) => template.id);
}

function model(type, apiFormats) {
  return { type, apiFormats };
}

function templateFor(type, apiFormats, id = undefined) {
  const templates = accessTemplates(model(type, apiFormats));
  const template = id === undefined ? templates[0] : templates.find((candidate) => candidate.id === id);
  assert.ok(template, `expected ${type} template ${id || '(first)'}`);
  return template;
}

function parseCurlCommand(command) {
  const url = command.match(/^curl '([^']+)'/)?.[1];
  const bodyText = command.match(/\n  -d '([\s\S]*)'$/)?.[1];
  assert.ok(url, `expected a quoted curl URL in ${command}`);
  assert.ok(bodyText, `expected a quoted JSON curl body in ${command}`);
  return { url, body: JSON.parse(bodyText) };
}

function extractCopyKey({ portalRequest, navigator, toast, t }) {
  const sourceFile = ts.createSourceFile(portalKeysPath, portalKeysSource, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  let declaration;
  function visit(node) {
    if (ts.isFunctionDeclaration(node) && node.name?.text === 'copyKey') declaration = node.getText(sourceFile);
    ts.forEachChild(node, visit);
  }
  visit(sourceFile);
  assert.ok(declaration, 'keys.tsx copyKey function should remain extractable for the counterexample harness');
  const module = { exports: {} };
  const output = ts.transpileModule(
    `module.exports = (function () { const mounted = { current: true }; ${declaration}; return { copyKey, mounted }; })();`,
    { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2023 } }
  ).outputText;
  new Function('module', 'portalRequest', 'navigator', 'toast', 't', output)(module, portalRequest, navigator, toast, t);
  return module.exports;
}

test('portal markdown blocks raw HTML and dangerous protocols while securing normal external links', () => {
  const output = renderMarkdown(
    [
      '<script>alert(1)</script>',
      '<img src=x onerror="alert(2)">',
      '<div onerror="alert(3)">unsafe html</div>',
      '[javascript](javascript:alert(4))',
      '[vbscript](vbscript:msgbox(5))',
      '[data](data:text/html,<script>alert(6)</script>)',
      '[safe](https://docs.example.test/guide)',
    ].join('\n\n')
  );

  assert.doesNotMatch(output, /<script\b/i);
  assert.doesNotMatch(output, /<img\b/i);
  assert.doesNotMatch(output, /onerror\s*=/i);
  assert.doesNotMatch(output, /href="(?:javascript|vbscript|data):/i);
  assert.match(output, /<a href="https:\/\/docs\.example\.test\/guide" target="_blank" rel="noopener noreferrer">safe<\/a>/);
  for (const unsafe of ['javascript:', 'vbscript:', 'data:text/html']) assert.doesNotMatch(output, new RegExp(unsafe, 'i'));

  assert.equal(safePortalURL('https://docs.example.test/guide'), 'https://docs.example.test/guide');
  assert.equal(safePortalURL('javascript:alert(1)'), '');
  assert.equal(safePortalURL('java\u0000script:alert(1)'), '');
  assert.equal(safePortalURL('data:text/html,<script>alert(1)</script>'), '');
});

test('real PortalMarkdown routes an unknown fenced language to CodeBlock text safely', async () => {
  observedCodeBlocks.length = 0;
  observedButtonProps = undefined;
  const source = 'const safe = true;';
  const output = renderMarkdown('```toString\n' + source + '\n```');
  assert.match(output, /<button[^>]*aria-label="Copy code"/);
  assert.equal(observedCodeBlocks.length, 1, 'PortalMarkdown should invoke the real CodeBlock once');
  const block = observedCodeBlocks[0];
  assert.equal(block.language, 'text', 'unknown prototype language must be selected as text by production markdown');
  assert.equal(block.code, source);
  await assert.doesNotReject(
    () => highlightCode(block.code, block.language),
    'the language selected by real PortalMarkdown must be accepted by real Shiki highlighting'
  );
});

test('real CodeBlockCopyButton onClick copies the CodeBlock source through a mocked clipboard', async () => {
  observedCodeBlocks.length = 0;
  observedButtonProps = undefined;
  const output = renderMarkdown('```javascript\nconst copied = 42;\n```');
  assert.match(output, /<button[^>]*aria-label="Copy code"/);
  assert.equal(observedCodeBlocks.length, 1);
  assert.equal(typeof observedButtonProps?.onClick, 'function', 'real CodeBlockCopyButton should provide an onClick handler');

  let copied;
  const originalWindowDescriptor = Object.getOwnPropertyDescriptor(globalThis, 'window');
  const originalNavigatorDescriptor = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  const originalSetTimeout = globalThis.setTimeout;
  Object.defineProperty(globalThis, 'window', { configurable: true, writable: true, value: {} });
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    writable: true,
    value: {
      clipboard: {
        writeText: async (value) => {
          copied = value;
        },
      },
    },
  });
  globalThis.setTimeout = (callback) => {
    callback();
    return 0;
  };
  try {
    await observedButtonProps.onClick();
  } finally {
    globalThis.setTimeout = originalSetTimeout;
    if (originalWindowDescriptor) Object.defineProperty(globalThis, 'window', originalWindowDescriptor);
    else delete globalThis.window;
    if (originalNavigatorDescriptor) Object.defineProperty(globalThis, 'navigator', originalNavigatorDescriptor);
    else delete globalThis.navigator;
  }

  assert.equal(copied, observedCodeBlocks[0].code, 'clipboard should receive the exact source held by CodeBlock context');
});

// Execute the production copy closure with explicit lifecycle and clipboard stubs.
test('keys copyKey reveals and writes the active group secret exactly once', async () => {
  const writes = [];
  let successCount = 0;
  const { copyKey, mounted } = extractCopyKey({
    portalRequest: async () => ({ revealKey: 'ah-synthetic-active-group-secret' }),
    navigator: { clipboard: { writeText: async (value) => writes.push(value) } },
    toast: {
      success: () => {
        successCount += 1;
      },
      error: () => assert.fail('active copy should not report an error'),
    },
    t: (key) => key,
  });

  await copyKey(42);
  assert.equal(mounted.current, true);
  assert.deepEqual(writes, ['ah-synthetic-active-group-secret']);
  assert.equal(successCount, 1);
  assert.match(quickStartSource, /const mounted = useRef\(true\)/);
  assert.match(quickStartSource, /if \(!mounted\.current \|\| !template \|\| !model\) return;/);
});

test('keys copyKey drops a delayed reveal after the group subtree unmounts', async () => {
  let resolveRequest;
  const request = new Promise((resolve) => {
    resolveRequest = resolve;
  });
  const writes = [];
  let successCount = 0;
  const { copyKey, mounted } = extractCopyKey({
    portalRequest: () => request,
    navigator: { clipboard: { writeText: async (value) => writes.push(value) } },
    toast: {
      success: () => {
        successCount += 1;
      },
      error: () => assert.fail('stale copy should not report an error'),
    },
    t: (key) => key,
  });

  const pending = copyKey(42);
  mounted.current = false;
  resolveRequest({ revealKey: 'ah-synthetic-old-group-secret' });
  await pending;

  assert.deepEqual(writes, [], 'a delayed reveal from an unmounted group must not reach clipboard');
  assert.equal(successCount, 0);
});

test('Codex is emitted only for Responses-capable chat models', () => {
  assert.deepEqual(ids(model('chat', ['openai/chat_completions'])), ['chat']);
  assert.deepEqual(ids(model('chat', ['openai/responses'])), ['responses', 'codex']);
  assert.deepEqual(ids(model('chat', ['openai/chat_completions', 'openai/responses'])), ['chat', 'responses', 'codex']);
  assert.deepEqual(ids(model('chat', ['typesafe/systemone'])), ['systemone']);
  assert.deepEqual(ids(model('chat', ['openai/decisions'])), ['decisions']);

  const codex = templateFor('chat', ['openai/responses'], 'codex');
  const codexCode = codex.code('https://axon.invalid', 'gpt-responses', 'secret');
  assert.match(codexCode, /wire_api = "responses"/);
  assert.doesNotMatch(codexCode, /chat_completions/);
});

test('native decisions and System One templates emit their expected wire shapes', () => {
  const systemone = parseCurlCommand(
    templateFor('chat', ['typesafe/systemone'], 'systemone').code('https://axon.invalid', 'native-model', 'secret')
  );
  assert.equal(systemone.url, 'https://axon.invalid/v1/systemone');
  assert.deepEqual(systemone.body, {
    model: 'native-model',
    state: 'This is a duplicate charge.',
    questions: { duplicate: { type: 'noul', instructions: 'Is this a duplicate charge?' } },
  });

  const commandcode = parseCurlCommand(
    templateFor('chat', ['commandcode/systemone'], 'systemone').code('https://axon.invalid', 'command-model', 'secret')
  );
  assert.equal(commandcode.url, 'https://axon.invalid/v1/systemone');
  assert.equal(commandcode.body.model, 'command-model');
  assert.deepEqual(commandcode.body.questions, systemone.body.questions);

  const decisions = parseCurlCommand(
    templateFor('chat', ['openai/decisions'], 'decisions').code('https://axon.invalid', 'decision-model', 'secret')
  );
  assert.equal(decisions.url, 'https://axon.invalid/v1/decisions');
  assert.deepEqual(decisions.body, {
    model: 'decision-model',
    input: 'This is a duplicate charge.',
    questions: [{ type: 'predicate', instructions: 'Is this a duplicate charge?' }],
  });
});

test('Jina embedding and Seedance native templates use their real endpoint and body contracts', () => {
  const jina = parseCurlCommand(
    templateFor('embedding', ['jina/embeddings'], 'embedding').code('https://axon.invalid', 'jina-embed', 'secret')
  );
  assert.equal(jina.url, 'https://axon.invalid/jina/v1/embeddings');
  assert.deepEqual(jina.body, { model: 'jina-embed', input: 'Hello' });

  const seedance = parseCurlCommand(
    templateFor('video_generation', ['seedance/video'], 'video').code('https://axon.invalid', 'seedance-video', 'secret')
  );
  assert.equal(seedance.url, 'https://axon.invalid/doubao/v3/contents/generations/tasks');
  assert.equal(seedance.body.model, 'seedance-video');
  assert.ok(Array.isArray(seedance.body.content));
  assert.deepEqual(seedance.body.content, [{ type: 'text', text: 'A quiet mountain lake' }]);
});

test('native-only and modality-specific protocols get dedicated templates', () => {
  assert.deepEqual(ids(model('chat', ['typesafe/systemone'])), ['systemone']);
  assert.deepEqual(ids(model('chat', ['commandcode/systemone'])), ['systemone']);
  assert.deepEqual(ids(model('chat', ['openai/decisions'])), ['decisions']);
  assert.deepEqual(ids(model('embedding', ['openai/embeddings'])), ['embedding']);
  assert.deepEqual(ids(model('rerank', ['jina/rerank'])), ['rerank']);
  assert.deepEqual(ids(model('image_generation', ['openai/image_generation'])), ['image']);
  assert.deepEqual(ids(model('video_generation', ['openai/video'])), ['video']);
  assert.equal(
    templateFor('chat', ['typesafe/systemone'], 'systemone')
      .code('https://axon.invalid', 'native-model', 'secret')
      .includes('/v1/systemone'),
    true
  );
  assert.equal(
    templateFor('chat', ['openai/decisions'], 'decisions').code('https://axon.invalid', 'native-model', 'secret').includes('/v1/decisions'),
    true
  );
});

test('models with no compatible protocol receive no template', () => {
  assert.deepEqual(ids(model('chat', ['openai/audio'])), []);
  assert.deepEqual(ids(model('embedding', ['openai/chat_completions'])), []);
  assert.deepEqual(ids(model('rerank', ['openai/responses'])), []);
  assert.deepEqual(ids(model('image_generation', ['openai/responses'])), []);
  assert.deepEqual(ids(model('video_generation', ['openai/chat_completions'])), []);
  assert.match(quickStartSource, /const templates = model \? accessTemplates\(model\) : \[\];/);
  assert.match(quickStartSource, /templates\.length > 0 \?/);
  assert.doesNotMatch(quickStartSource, /AXONHUB_API_KEY/);
  assert.match(quickStartSource, /disabled=\{!selectedKey \|\| revealing\}/);
});

const {
  maskSubscriptionURL,
  interpolateSubscriptionCommand,
  isSubscriptionDependentCommand,
  buildKikiSubscribeSchemeURL,
  buildOSInstallCommand,
  buildCodexConfigToml,
  buildCodexEnvCommand,
  buildCodexTasteCommand,
  CODEX_TASTE_ARCHIVE_PATH,
  CODEX_TASTE_INSTALL_CMD,
  CODEX_TASTE_REPO_URL,
  GIT_FOR_WINDOWS_MIRROR_URL,
  GIT_FOR_WINDOWS_OFFICIAL_URL,
  filterDownloadsByOS,
  resolveOSDownloads,
  resolveGatewayDataOrigin,
  resolvePortalWebOrigin,
  splitFullName,
  cohortLabelKey,
  toQuotaBarWindows,
  formatApiFormatLabels,
  resolveSeriesWireFormatLabels,
  deriveModelAccessPolicy,
  modelSupportsSurface,
  extractSeriesContextBadge,
  classifySeriesFamily,
  groupModelSeries,
  annotatePortalSeries,
  buildBatchSkillInstallPrompt,
  selectFeaturedSkills,
  formatSkillSize,
} = load('features/portal/portal-helpers.ts');

test('subscription URL masking preserves origin and trailing 8 hex chars while hiding secret token', () => {
  const token = 'a'.repeat(56) + '1234abcd';
  const raw = `https://kiki.zjuam.art/api/sub/${token}.tgz`;
  const masked = maskSubscriptionURL(raw);
  assert.equal(masked, 'https://kiki.zjuam.art/api/sub/••••••••1234abcd.tgz');
  assert.equal(masked.includes(token), false);
});

test('OS install command, kiki://subscribe deep-link, gateway data origin split, and desktop zero-CLI flow', () => {
  const sub = 'https://kiki.zjuam.art/api/sub/' + 'b'.repeat(64) + '.tgz';
  assert.equal(
    interpolateSubscriptionCommand('kiki space subscribe "https://kiki.zjuam.art/api/sub/<your_sub_token>.tgz"', sub),
    `kiki space subscribe "${sub}"`
  );
  assert.equal(
    interpolateSubscriptionCommand('install.sh --apply "<sub_url>"', sub),
    `install.sh --apply "${sub}"`
  );
  assert.equal(interpolateSubscriptionCommand('kiki space subscribe "<sub_url>"', ''), '');
  assert.equal(isSubscriptionDependentCommand('kiki space subscribe "https://api.zjuam.art/api/sub/<your_sub_token>.tgz"'), true);
  assert.equal(isSubscriptionDependentCommand('kiki --version'), false);

  // Desktop Windows/macOS/Android are zero-CLI; only Linux returns terminal install command using subscription origin
  assert.equal(buildOSInstallCommand('windows', sub), '');
  assert.equal(buildOSInstallCommand('macos', sub), '');
  assert.equal(buildOSInstallCommand('android', sub), '');
  assert.match(buildOSInstallCommand('linux', sub), new RegExp(`https://kiki\\.zjuam\\.art/install\\.sh.*--apply "${sub}"`));
  assert.match(
    buildOSInstallCommand('linux', 'https://custom.lab.edu/api/sub/abc.tgz'),
    /^curl -fsSL https:\/\/custom\.lab\.edu\/install\.sh \| bash -s -- --apply "https:\/\/custom\.lab\.edu\/api\/sub\/abc\.tgz"$/
  );
  assert.equal(buildOSInstallCommand('linux', ''), '');

  // Official Kiki desktop deep-link contract (`mode=auto|once`)
  const autoScheme = buildKikiSubscribeSchemeURL(sub, 'auto');
  const onceScheme = buildKikiSubscribeSchemeURL(sub, 'once');
  assert.match(autoScheme, /^kiki:\/\/subscribe\?url=https%3A%2F%2Fkiki\.zjuam\.art%2Fapi%2Fsub%2F.*&name=.*&mode=auto$/);
  assert.match(onceScheme, /&mode=once$/);

  const dataOrigin = resolveGatewayDataOrigin('https://kiki.zjuam.art');
  assert.equal(dataOrigin, 'https://api.zjuam.art');
  assert.equal(resolveGatewayDataOrigin('http://127.0.0.1:18190'), 'https://api.zjuam.art');
  assert.equal(resolveGatewayDataOrigin('https://custom.example.org'), 'https://custom.example.org');
  const responsesTemplates = accessTemplates({
    id: 'gpt-6.2-sol',
    type: 'chat',
    apiFormats: ['openai/responses'],
  });
  assert.deepEqual(
    responsesTemplates.map((t) => t.id),
    ['codex'],
    'GPT models must only expose Codex CLI template, never raw curl scripts'
  );
  assert.match(responsesTemplates[0].code(dataOrigin, 'gpt-6.2-sol', 'sk-test'), /https:\/\/api\.zjuam\.art\/v1/);
});

test('live apiFormats badges, access policy, template safety enforcement, and family + special grouping obey authoritative rules', () => {
  // Real wire formats come strictly from AxonHub apiFormats (never guessed from model names)
  assert.deepEqual(formatApiFormatLabels(['openai/chat_completions', 'anthropic/messages']), ['Chat Completions', 'Messages']);
  assert.deepEqual(formatApiFormatLabels(['openai/responses']), ['Responses']);
  assert.deepEqual(formatApiFormatLabels(['typesafe/systemone']), ['SystemOne']);
  assert.deepEqual(formatApiFormatLabels(['http/raw']), ['Raw HTTP']);

  const liveModelMap = new Map([
    ['gemini-4-neon', { id: 'gemini-4-neon', type: 'chat', developer: 'google', apiFormats: ['anthropic/messages'], contextLength: 700000 }],
    ['gpt-6.2-sol', { id: 'gpt-6.2-sol', type: 'chat', developer: 'openai', apiFormats: ['openai/responses'], contextLength: 600000 }],
    ['claude-opus-5-5', { id: 'claude-opus-5-5', type: 'chat', developer: 'anthropic', apiFormats: ['anthropic/messages'], contextLength: 200000 }],
    ['deepseek-v4.1-flash', { id: 'deepseek-v4.1-flash', type: 'chat', developer: 'deepseek', apiFormats: ['openai/chat_completions', 'anthropic/messages'], contextLength: 500000 }],
    ['typesafe/jev', { id: 'typesafe/jev', type: 'chat', developer: 'typesafe', apiFormats: ['typesafe/systemone'], contextLength: null }],
    ['cloud-media', { id: 'cloud-media', type: 'image_generation', developer: 'lab', apiFormats: ['http/raw'], contextLength: null }],
  ]);

  const deepseekPolicy = deriveModelAccessPolicy('deepseek-v4.1-flash', ['openai/chat_completions', 'anthropic/messages'], 'chat');
  assert.equal(deepseekPolicy.accessTier, 'api_allowed');
  assert.deepEqual(deepseekPolicy.supportedSurfaces, ['kiki', 'other_harness', 'api']);
  assert.equal(modelSupportsSurface(deepseekPolicy, 'kiki'), true);
  assert.equal(modelSupportsSurface(deepseekPolicy, 'other_harness'), true);
  assert.equal(modelSupportsSurface(deepseekPolicy, 'api'), true);
  assert.equal(modelSupportsSurface(deepseekPolicy, 'codex'), false);

  const solPolicy = deriveModelAccessPolicy('gpt-6.2-sol', ['openai/responses'], 'chat');
  assert.equal(solPolicy.accessTier, 'codex_harness');
  assert.deepEqual(solPolicy.supportedSurfaces, ['kiki', 'codex']);
  assert.deepEqual(deriveModelAccessPolicy('gpt-6-luna', ['openai/responses'], 'chat').supportedSurfaces, ['kiki', 'codex']);
  assert.deepEqual(deriveModelAccessPolicy('codex-auto-review', ['openai/responses'], 'chat').supportedSurfaces, ['kiki', 'codex']);

  for (const agyModel of ['gemini-4-neon', 'gemini-4-carbon', 'gemini-4-hydrogen', 'claude-opus-5-5']) {
    const p = deriveModelAccessPolicy(agyModel, ['anthropic/messages'], 'chat');
    assert.equal(p.accessTier, 'kiki_only', agyModel);
    assert.deepEqual(p.supportedSurfaces, ['kiki'], agyModel);
  }

  for (const harnessModel of ['swe-2.1', 'swe-2', 'k3.1-pro']) {
    const p = deriveModelAccessPolicy(harnessModel, ['anthropic/messages'], 'chat');
    assert.equal(p.accessTier, 'other_harness', harnessModel);
    assert.deepEqual(p.supportedSurfaces, ['kiki', 'other_harness'], harnessModel);
    assert.equal(modelSupportsSurface(p, 'api'), false, harnessModel);
  }

  const jevPolicy = deriveModelAccessPolicy('typesafe/jev', ['typesafe/systemone'], 'chat');
  assert.equal(jevPolicy.accessTier, 'internal_auto');
  assert.deepEqual(jevPolicy.supportedSurfaces, []);

  const mediaPolicy = deriveModelAccessPolicy('cloud-media', ['http/raw'], 'image_generation');
  assert.equal(mediaPolicy.accessTier, 'cloud_media');
  assert.deepEqual(mediaPolicy.supportedSurfaces, []);

  // Overlapping surface template policy:
  // - AGY models (Gemini 4 / Claude Opus 5.5): []
  // - GPT models: ['codex']
  // - SWE-2.1 & Kimi K3.1 Pro: ['claude-code-dsh', 'opencode-compatible'] (zero raw chat/curl scripts!)
  // - DeepSeek V4.1 Flash: ['claude-code-dsh', 'opencode-compatible', 'translate-config', 'chat', 'chat-curl']
  assert.deepEqual(ids({ id: 'gemini-4-neon', type: 'chat', apiFormats: ['anthropic/messages', 'gemini/contents'] }), []);
  assert.deepEqual(ids({ id: 'claude-opus-5-5', type: 'chat', apiFormats: ['anthropic/messages'] }), []);
  assert.deepEqual(ids({ id: 'swe-2.1', type: 'chat', apiFormats: ['anthropic/messages'] }), ['claude-code-dsh', 'opencode-compatible']);
  assert.deepEqual(ids({ id: 'swe-2', type: 'chat', apiFormats: ['anthropic/messages'] }), ['claude-code-dsh', 'opencode-compatible']);
  assert.deepEqual(ids({ id: 'k3.1-pro', type: 'chat', apiFormats: ['anthropic/messages'] }), ['claude-code-dsh', 'opencode-compatible']);
  assert.deepEqual(ids({ id: 'gpt-6.2-sol', type: 'chat', apiFormats: ['openai/responses', 'openai/chat_completions'] }), ['codex']);
  assert.deepEqual(ids({ id: 'deepseek-v4.1-flash', type: 'chat', apiFormats: ['openai/chat_completions'] }), [
    'claude-code-dsh',
    'opencode-compatible',
    'translate-config',
    'chat',
    'chat-curl',
  ]);

  const sweTemplates = accessTemplates({ id: 'swe-2.1', type: 'chat', apiFormats: ['anthropic/messages'] });
  const sweClaudeCode = sweTemplates[0].code('https://api.zjuam.art', 'swe-2.1', 'ah-real-swe-key');
  assert.match(sweClaudeCode, /ANTHROPIC_BASE_URL="https:\/\/api\.zjuam\.art"/);
  assert.match(sweClaudeCode, /ANTHROPIC_AUTH_TOKEN="ah-real-swe-key"/);
  assert.match(sweClaudeCode, /ANTHROPIC_MODEL="swe-2\.1"/);
  const sweOpenCode = sweTemplates[1].code('https://api.zjuam.art', 'swe-2.1', 'ah-real-swe-key');
  assert.match(sweOpenCode, /base_url = "https:\/\/api\.zjuam\.art\/v1"/);
  assert.match(sweOpenCode, /model = "swe-2\.1"/);

  // Verify unified desktop-first zju_lab Codex config.toml & env helpers
  const codexTpl = accessTemplates({ id: 'gpt-6.2-sol', type: 'chat', apiFormats: ['openai/responses'] })[0];
  assert.equal(codexTpl.label, 'OpenAI Codex 桌面端 / CLI (config.toml)');
  const codexRendered = codexTpl.code('https://api.zjuam.art', 'gpt-6.2-sol', 'ah-real-key-123');
  assert.match(codexRendered, /model = "gpt-6\.2-sol"/);
  assert.match(codexRendered, /model_context_window = 600000/);
  assert.match(codexRendered, /model_auto_compact_token_limit = 400000/);
  assert.match(codexRendered, /approvals_reviewer = "auto_review"/);
  assert.match(codexRendered, /model_provider = "zju_lab"/);
  assert.match(codexRendered, /max_concurrent_threads_per_session = 15/);
  assert.match(codexRendered, /\[model_providers\.zju_lab\]/);
  assert.match(codexRendered, /name = "ZJU Lab Gateway"/);
  assert.match(codexRendered, /model_catalog_url = "https:\/\/api\.zjuam\.art\/v1\/models"/);
  assert.match(codexRendered, /experimental_bearer_token = "ah-real-key-123"/);
  assert.match(codexRendered, /supports_websockets = false/);
  assert.match(codexRendered, /stream_idle_timeout_ms = 300000/);
  assert.doesNotMatch(codexRendered, /model_provider = "axonhub"/);
  assert.doesNotMatch(codexRendered, /ANTHROPIC_BASE_URL/);

  const codexEnvToml = buildCodexConfigToml('https://example.test/v1/', 'gpt-6-luna', 'ah-unused', 'env');
  assert.match(codexEnvToml, /model = "gpt-6-luna"/);
  assert.match(codexEnvToml, /model_catalog_url = "https:\/\/example\.test\/v1\/models"/);
  assert.match(codexEnvToml, /env_key = "ZJU_LAB_API_KEY"/);
  assert.doesNotMatch(codexEnvToml, /experimental_bearer_token/);

  assert.match(buildCodexEnvCommand('windows', 'ah-secret-win'), /SetEnvironmentVariable\("ZJU_LAB_API_KEY", "ah-secret-win", "User"\)/);
  assert.match(buildCodexEnvCommand('unix', 'ah-secret-mac'), /export ZJU_LAB_API_KEY="ah-secret-mac"/);
  assert.equal(CODEX_TASTE_REPO_URL, 'https://github.com/NB-Corp/gpt-with-taste');
  assert.equal(CODEX_TASTE_ARCHIVE_PATH, '/api/codex/gpt-with-taste.tgz');
  assert.match(CODEX_TASTE_INSTALL_CMD, /NB-Corp\/gpt-with-taste\.git.*node scripts\/install\.mjs --hooks/);
  assert.equal(resolvePortalWebOrigin('http://127.0.0.1:5173'), 'https://kiki.zjuam.art');
  assert.match(
    buildCodexTasteCommand('windows', 'http://127.0.0.1:5173'),
    /curl\.exe -fsSL https:\/\/kiki\.zjuam\.art\/api\/codex\/gpt-with-taste\.tgz -o gpt-with-taste\.tgz; tar\.exe -xzf gpt-with-taste\.tgz/
  );
  assert.match(
    buildCodexTasteCommand('unix', 'https://kiki.zjuam.art'),
    /curl -fsSL https:\/\/kiki\.zjuam\.art\/api\/codex\/gpt-with-taste\.tgz \| tar -xz && cd gpt-with-taste && node scripts\/install\.mjs --hooks/
  );
  assert.equal(buildCodexTasteCommand('git'), CODEX_TASTE_INSTALL_CMD);

  const sample = [
    { slug: 'gemini-4-neon', title: 'Gemini 4 Neon', subtitle: '', badge: '', models: ['gemini-4-neon'], whenToUse: '', expectedQuota: '', availability: 'abundant', windows: [], autoDiscovered: false },
    { slug: 'gpt-6-2-sol', title: 'GPT-6.2 Sol', subtitle: '', badge: '', models: ['gpt-6.2-sol'], whenToUse: '', expectedQuota: '', availability: 'healthy', windows: [], autoDiscovered: false },
    { slug: 'claude-opus', title: 'Claude Opus 5.5', subtitle: '', badge: '', models: ['claude-opus-5-5'], whenToUse: '', expectedQuota: '', availability: 'unknown', windows: [], autoDiscovered: false },
    { slug: 'deepseek', title: 'DeepSeek V4.1 Flash', subtitle: '', badge: '', models: ['deepseek-v4.1-flash'], whenToUse: '', expectedQuota: '', availability: 'healthy', windows: [], autoDiscovered: false },
    { slug: 'jev', title: 'typesafe/jev', subtitle: '', badge: '', models: ['typesafe/jev'], whenToUse: '', expectedQuota: '', availability: 'unknown', windows: [], autoDiscovered: true },
    { slug: 'cloud-media', title: 'cloud-media', subtitle: '', badge: '', models: ['cloud-media'], whenToUse: '', expectedQuota: '', availability: 'healthy', windows: [], autoDiscovered: true },
  ];
  assert.equal(extractSeriesContextBadge(sample[0], liveModelMap), '700k');
  assert.deepEqual(resolveSeriesWireFormatLabels(sample[3], liveModelMap), ['Chat Completions', 'Messages']);
  assert.deepEqual(resolveSeriesWireFormatLabels(sample[4], liveModelMap), ['SystemOne']);
  assert.deepEqual(resolveSeriesWireFormatLabels(sample[5], liveModelMap), ['Raw HTTP']);
  assert.deepEqual(
    groupModelSeries(sample, 'family', liveModelMap).map((g) => g.key),
    ['google', 'openai', 'anthropic', 'open_coding', 'special']
  );

  // Full name split & cohort mapping
  assert.deepEqual(splitFullName('王小明'), { fullName: '王小明', firstName: '小明', lastName: '王' });
  assert.deepEqual(splitFullName('Alice Zhang'), { fullName: 'Alice Zhang', firstName: 'Alice', lastName: 'Zhang' });
  assert.equal(cohortLabelKey('ren-group'), 'portal.cohorts.renGroup');
  assert.equal(cohortLabelKey('cao-group'), 'portal.cohorts.caoGroup');
  assert.equal(cohortLabelKey('lab-core'), 'portal.cohorts.labCore');
});

test('special edition decorates only ready installers and suppresses only their bundled Git prerequisite', () => {
  const configured = [
    { platform: 'windows', label: 'Kiki', url: '/api/kiki/download/windows-x64', note: 'Original' },
    { platform: 'windows', label: 'Git for Windows', url: 'https://gitforwindows.org/', note: '' },
    { platform: 'macos', label: 'Kiki Intel', url: '/api/kiki/download/macos-x64', note: '' },
  ];
  const latest = { version: 'v0.6.2', specialEdition: true, specialTargets: { 'windows-x64': 'Bundled Git Bash', 'macos-arm64': 'Apple Silicon special' } };
  for (const entries of [configured, []]) {
    const windows = resolveOSDownloads(entries, 'windows', latest);
    assert.equal(windows.length, 1);
    assert.equal(windows[0].url, '/api/kiki/mirror/windows-x64');
    assert.equal(windows[0].note, 'Bundled Git Bash');
    assert.equal(windows[0].fallbackUrl, '/api/kiki/download/windows-x64');
    assert.equal(windows[0].fallbackKind, 'github-public');
  }
  const mac = resolveOSDownloads(configured, 'macos', latest);
  assert.deepEqual(mac.map((d) => [d.url, d.fallbackKind]), [
    ['/api/kiki/mirror/macos-arm64', 'github-public'],
    ['/api/kiki/mirror/macos-x64', 'github'],
  ]);
  assert.equal(mac[0].note, 'Apple Silicon special');
  assert.equal(resolveOSDownloads([], 'windows', { ...latest, specialTargets: { 'macos-arm64': 'Apple Silicon special' } })[1].fallbackKind, 'official');
});

test('resolveOSDownloads guarantees campus mirror Kiki downloads with GitHub fallback and domestic Git for Windows mirror', () => {
  const latest = {
    tag: 'kiki-v0.6.0-beta.3',
    version: 'v0.6.0-beta.3',
    prerelease: true,
    publishedAt: '2026-11-25T00:00:00Z',
    releaseUrl: 'https://github.com/X-T-E-R/kiki/releases/tag/kiki-v0.6.0-beta.3',
    assets: {},
  };
  const winFallback = resolveOSDownloads([], 'windows', latest);
  assert.equal(winFallback.length, 2);
  assert.equal(winFallback[0].url, '/api/kiki/mirror/windows-x64');
  assert.equal(winFallback[0].fallbackUrl, '/api/kiki/download/windows-x64');
  assert.equal(winFallback[0].isPrimary, true);
  assert.match(winFallback[0].note, /本站镜像直连.*v0\.6\.0-beta\.3/);
  assert.equal(winFallback[1].url, GIT_FOR_WINDOWS_MIRROR_URL);
  assert.equal(winFallback[1].fallbackUrl, GIT_FOR_WINDOWS_OFFICIAL_URL);
  assert.equal(winFallback[1].isPrimary, false);

  const macFallback = resolveOSDownloads([], 'macos', latest);
  assert.deepEqual(
    macFallback.map((d) => d.url),
    ['/api/kiki/mirror/macos-arm64', '/api/kiki/mirror/macos-x64']
  );
  assert.deepEqual(
    macFallback.map((d) => d.fallbackUrl),
    ['/api/kiki/download/macos-arm64', '/api/kiki/download/macos-x64']
  );

  // Even when admin configures legacy /api/kiki/download/* + git-scm.com, primary upgrades to mirror with fallback preserved
  const mixed = resolveOSDownloads(
    [
      { platform: 'windows', label: 'Git for Windows', url: 'https://git-scm.com/downloads/win', note: '前置依赖' },
      { platform: 'windows', label: 'Kiki Desktop (Windows x64)', url: '/api/kiki/download/windows-x64', note: '最新版' },
    ],
    'windows',
    latest
  );
  assert.equal(mixed[0].label, 'Kiki Desktop (Windows x64)');
  assert.equal(mixed[0].url, '/api/kiki/mirror/windows-x64');
  assert.equal(mixed[0].fallbackUrl, '/api/kiki/download/windows-x64');
  assert.equal(mixed[0].isPrimary, true);
  assert.equal(mixed[1].label, 'Git for Windows');
  assert.equal(mixed[1].url, GIT_FOR_WINDOWS_MIRROR_URL);
  assert.equal(mixed[1].fallbackUrl, GIT_FOR_WINDOWS_OFFICIAL_URL);
  assert.equal(mixed[1].isPrimary, false);
});

test('selectFeaturedSkills highlights aigc-detector and core lab skills strictly from live data', () => {
  const live = [
    { slug: 'misc-tool', name: 'Misc', summary: '', category: 'Other', tags: [], version: '1.0.0', sizeBytes: 100, sha256: '1', downloadURL: '/a', aiInstallPrompt: 'p' },
    { slug: 'nb-writing', name: 'NB Writing', summary: '', category: '写作', tags: ['推荐'], version: '1.0.0', sizeBytes: 100, sha256: '2', downloadURL: '/b', aiInstallPrompt: 'p' },
    { slug: 'aigc-detector', name: 'AIGC Detector', summary: '', category: '检测', tags: ['推荐'], version: '1.0.0', sizeBytes: 100, sha256: '3', downloadURL: '/c', aiInstallPrompt: 'p' },
    { slug: 'paper-search', name: 'Paper Search', summary: '', category: '文献', tags: ['推荐'], version: '1.0.0', sizeBytes: 100, sha256: '4', downloadURL: '/d', aiInstallPrompt: 'p' },
    { slug: 'parametric-cad', name: 'CAD', summary: '', category: 'CAD', tags: ['推荐'], version: '1.0.0', sizeBytes: 100, sha256: '5', downloadURL: '/e', aiInstallPrompt: 'p' },
  ];
  assert.deepEqual(
    selectFeaturedSkills(live, 4).map((s) => s.slug),
    ['aigc-detector', 'paper-search', 'nb-writing', 'parametric-cad']
  );
  assert.deepEqual(selectFeaturedSkills([], 4), []);
});

test('batch skill install prompt lists every selected archive URL and SHA256 in one pasteable instruction', () => {
  const skills = [
    { slug: 'paper-search', name: 'Paper Search', summary: '', category: '文献', tags: [], version: '1.0.0', sizeBytes: 5300, sha256: 'aaaa1111bbbb2222', downloadURL: '/api/skills/paper-search.tgz', aiInstallPrompt: 'single-1' },
    { slug: 'cloud-media', name: 'Cloud Media', summary: '', category: '媒体', tags: [], version: '1.0.0', sizeBytes: 9100, sha256: 'cccc3333dddd4444', downloadURL: '/api/skills/cloud-media.tgz', aiInstallPrompt: 'single-2' },
  ];
  assert.equal(buildBatchSkillInstallPrompt([skills[0]], 'https://kiki.zjuam.art'), 'single-1');
  const batch = buildBatchSkillInstallPrompt(skills, 'https://kiki.zjuam.art');
  assert.match(batch, /2 个/);
  assert.match(batch, /https:\/\/kiki\.zjuam\.art\/api\/skills\/paper-search\.tgz/);
  assert.match(batch, /aaaa1111bbbb2222/);
  assert.match(batch, /https:\/\/kiki\.zjuam\.art\/api\/skills\/cloud-media\.tgz/);
  assert.match(batch, /cccc3333dddd4444/);
});

test('download link filtering strictly matches normalized platform tokens and never misclassifies labels or darwin', () => {
  const links = [
    { platform: 'windows', label: 'Kiki CLI for Windows', url: 'https://kiki.zjuam.art/win.exe', note: '' },
    { platform: 'darwin-arm64', label: 'macOS Apple Silicon', url: 'https://kiki.zjuam.art/mac.dmg', note: '' },
  ];
  assert.deepEqual(
    filterDownloadsByOS(links, 'windows').map((d) => d.platform),
    ['windows'],
    'darwin-arm64 must never match windows'
  );
  assert.deepEqual(
    filterDownloadsByOS(links, 'macos').map((d) => d.platform),
    ['darwin-arm64']
  );
  assert.deepEqual(
    filterDownloadsByOS(links, 'linux').map((d) => d.platform),
    [],
    'Windows CLI label must never match linux'
  );
});

test('toQuotaBarWindows projects only active non-expired rolling percentage windows and never fabricates meters', () => {
  const nowMs = Date.parse('2026-11-25T10:00:00Z');
  assert.deepEqual(toQuotaBarWindows([], nowMs), []);
  const projected = toQuotaBarWindows(
    [
      { key: '5h', label: '5h', usageRatio: 0.25, remainingPercent: 75, resetAt: '2026-11-25T12:00:00Z' },
      { key: '7d', label: '7d', usageRatio: 0.46, remainingPercent: 54, resetAt: '2026-11-25T09:59:59Z' },
      { key: 'bad', label: 'bad', usageRatio: Number.NaN, remainingPercent: 0, resetAt: null },
    ],
    nowMs
  );
  assert.equal(projected.length, 1, 'expired 7d window must be dropped rather than fabricating a 100% bar');
  assert.equal(projected[0].key, '5h');
  assert.equal(projected[0].unit, '%');
  assert.equal(projected[0].usageRatio, 0.25);
});

test('formatSkillSize formats bytes, KB, and MB cleanly', () => {
  assert.equal(formatSkillSize(512), '512 B');
  assert.equal(formatSkillSize(26361), '25.7 KB');
  assert.equal(formatSkillSize(181809), '178 KB');
  assert.equal(formatSkillSize(2 * 1024 * 1024), '2.00 MB');
});

test('root branding, auth portal-path isolation, command menu, signup reminder, domain split, and dynamic model ledger obey invariants', () => {
  const rootSource = readFileSync(join(sourceRoot, 'routes/__root.tsx'), 'utf8');
  assert.doesNotMatch(rootSource, /useBrandSettings/, '__root.tsx must use public useSystemStatus rather than /admin/graphql brandSettings');

  const authSource = readFileSync(join(sourceRoot, 'features/auth/data/auth.ts'), 'utf8');
  assert.match(authSource, /isPortalRoute/, 'useMe must avoid calling /admin/graphql on /portal/* even for legacy sessions');

  const helpersSource = readFileSync(join(sourceRoot, 'features/portal/portal-helpers.ts'), 'utf8');
  assert.match(helpersSource, /DEFAULT_PORTAL_WEB_ORIGIN = 'https:\/\/kiki\.zjuam\.art'/);
  assert.match(helpersSource, /DEFAULT_GATEWAY_DATA_ORIGIN = 'https:\/\/api\.zjuam\.art'/);

  const layoutSource = readFileSync(join(sourceRoot, 'features/portal/layout.tsx'), 'utf8');
  assert.match(layoutSource, /to='\/portal\/profile'/, 'portal sidebar account settings must stay inside /portal/profile');
  assert.doesNotMatch(layoutSource, /to='\/settings\/profile'/);
  assert.match(layoutSource, /PortalBrandMark/, 'portal layout must render bespoke optical vector brand mark');
  assert.doesNotMatch(layoutSource, /logo\.jpg/, 'portal layout must not fall back to legacy AxonHub logo.jpg');
  assert.match(layoutSource, /sticky top-14.*h-\[calc\(100dvh-3\.5rem\)\]/, 'desktop sidebar must be viewport-pinned to stop bottom-left jump');

  const useLanguageSource = readFileSync(join(sourceRoot, 'hooks/useLanguage.ts'), 'utf8');
  assert.match(useLanguageSource, /updateProfile/, 'portal language switch must use /portal/graphql updateProfile');

  const i18nSource = readFileSync(join(sourceRoot, 'lib/i18n.ts'), 'utf8');
  assert.match(i18nSource, /fallbackLng:\s*'zh'/, 'default language must be Chinese');

  const keysPageSource = readFileSync(join(sourceRoot, 'features/portal/keys.tsx'), 'utf8');
  assert.doesNotMatch(keysPageSource, /<QuickStart/, 'QuickStart belongs on /portal/models, not /portal/keys');

  const modelsPageSource = readFileSync(join(sourceRoot, 'features/portal/models.tsx'), 'utf8');
  assert.match(modelsPageSource, /<QuickStart/, 'QuickStart must be mounted on /portal/models');

  const overviewSource = readFileSync(join(sourceRoot, 'features/portal/overview.tsx'), 'utf8');
  assert.match(overviewSource, /PortalTipsPanel/, 'portal overview must render structured Tips panel');
  assert.doesNotMatch(overviewSource, /PoolQuotaLedger/, 'portal overview must stay bounded without duplicating full model ledger');

  const authShellSource = readFileSync(join(sourceRoot, 'features/auth/components/editorial-auth-shell.tsx'), 'utf8');
  assert.match(authShellSource, /PortalBrandMark/);
  assert.doesNotMatch(authShellSource, /logo\.jpg/);

  const publicSkillsSource = readFileSync(join(sourceRoot, 'features/portal/public-skills.tsx'), 'utf8');
  assert.match(publicSkillsSource, /PortalBrandMark/);
  assert.doesNotMatch(publicSkillsSource, /logo\.jpg/);

  const indexHtml = readFileSync(join(frontendRoot, 'index.html'), 'utf8');
  assert.match(indexHtml, /portal-favicon\.svg/);

  const commandMenuSource = readFileSync(join(sourceRoot, 'components/command-menu.tsx'), 'utf8');
  assert.match(commandMenuSource, /accessMode === 'portal'/);
  assert.match(commandMenuSource, /startsWith\('\/skills'\)/);

  const signUpFormSource = readFileSync(join(sourceRoot, 'features/auth/sign-up/components/sign-up-form.tsx'), 'utf8');
  assert.match(signUpFormSource, /passwordSafetyReminder/);
  assert.doesNotMatch(signUpFormSource, /axinv_/, 'sign-up-form must not hardcode axinv_ placeholder or prefix');
  assert.match(signUpFormSource, /\[A-Za-z0-9\._-\]\{4,128\}/, 'sign-up-form must allow custom 4-128 char codes such as amgroup_in_zju');

  const inviteDialogSource = readFileSync(join(sourceRoot, 'features/users/components/users-invite-dialog.tsx'), 'utf8');
  assert.match(inviteDialogSource, /invite-custom-code/, 'admin invite dialog must support optional custom invite code');

  const zhPortalRaw = readFileSync(join(sourceRoot, 'locales/zh-CN/portal.json'), 'utf8');
  const enPortalRaw = readFileSync(join(sourceRoot, 'locales/en/portal.json'), 'utf8');
  assert.doesNotMatch(zhPortalRaw, /\b(CPR|Devin|Sub2|Nailong)\b/i, 'portal zh-CN copy must never leak upstream pool codenames');
  assert.doesNotMatch(enPortalRaw, /\b(CPR|Devin|Sub2|Nailong)\b/i, 'portal en copy must never leak upstream pool codenames');

  const viteConfig = readFileSync(join(frontendRoot, 'vite.config.ts'), 'utf8');
  assert.match(viteConfig, /'\/install\.sh':/, 'vite proxy must forward /install.sh');

  const zhPortal = JSON.parse(zhPortalRaw);
  const enPortal = JSON.parse(enPortalRaw);
  assert.match(zhPortal['registration.passwordSafetyReminder'], /建议不要使用自己的常用密码/);
  assert.deepEqual(
    Object.keys(zhPortal).sort(),
    Object.keys(enPortal).sort(),
    'zh-CN/portal.json and en/portal.json must maintain 100% exact key parity'
  );
  assert.doesNotMatch(zhPortalRaw, /百万字|1M 超长|十几篇长综述|受管 Agent Harness|工具顺序风控/i);
  assert.doesNotMatch(zhPortalRaw, /角色：Kiki/);
  assert.doesNotMatch(enPortalRaw, /Persona:\s*Kiki/);
  assert.match(zhPortal['portal.tips.wechatDesc'], /角色：小助理/);
  assert.match(enPortal['portal.tips.wechatDesc'], /Persona: Assistant \(小助理\)/);
  assert.match(zhPortal['portal.step3Desc'], /开启普通工作会话/);
  assert.match(zhPortal['portal.step3Desc'], /小助理/);
  assert.match(enPortal['portal.step3Desc'], /regular work session/);
  assert.match(enPortal['portal.step3Desc'], /Assistant \(小助理\)/);
  assert.match(zhPortal['portal.osGatekeeperWindows'], /SmartScreen.*更多信息.*仍要运行/);
  assert.match(zhPortal['portal.osGatekeeperMacOS'], /Control.*打开/);
  assert.match(zhPortal['portal.importSequenceHint'], /先安装并打开一次.*一键导入到 Kiki.*复制订阅链接/);
  assert.match(enPortal['portal.osGatekeeperWindows'], /SmartScreen.*More info.*Run anyway/);
  assert.match(enPortal['portal.osGatekeeperMacOS'], /Control-click.*Open/);
  assert.match(enPortal['portal.importSequenceHint'], /Install and open Kiki Desktop once first.*Import into Kiki/i);
  for (const key of [
    'portal.starterPrompts.paperComparePrompt',
    'portal.starterPrompts.dataTablePrompt',
    'portal.starterPrompts.codeDebugPrompt',
  ]) {
    assert.ok(zhPortal[key] && zhPortal[key].length > 10, `missing zh starter prompt ${key}`);
    assert.ok(enPortal[key] && enPortal[key].length > 10, `missing en starter prompt ${key}`);
  }
  const onboardingSpineSource = readFileSync(join(sourceRoot, 'features/portal/onboarding-spine.tsx'), 'utf8');
  assert.match(onboardingSpineSource, /data-testid='os-gatekeeper-tip'/);
  assert.match(onboardingSpineSource, /data-testid='kiki-import-sequence-hint'/);
  assert.match(onboardingSpineSource, /data-testid='kiki-starter-prompts'/);
  assert.doesNotMatch(zhPortalRaw, /\p{Extended_Pictographic}/u, 'portal zh-CN copy must contain zero UI emojis');
  assert.doesNotMatch(enPortalRaw, /\p{Extended_Pictographic}/u, 'portal en copy must contain zero UI emojis');

  const ledgerSource = readFileSync(join(sourceRoot, 'features/portal/pool-quota-ledger.tsx'), 'utf8');
  assert.doesNotMatch(ledgerSource, /gemini-4-neon|gpt-6\.2-sol|deepseek-v4\.1-flash/, 'PoolQuotaLedger must be 100% data-driven with zero hardcoded models');
  assert.match(ledgerSource, /barWindows\.length > 0/, 'QuotaWindowBars must only render when real rolling windows exist');

  // Ensure zero stale legacy guide slugs, private repo names, or UI emojis remain in portal features
  for (const file of ['overview.tsx', 'onboarding-spine.tsx', 'portal-tips-panel.tsx', 'models.tsx', 'quick-start.tsx', 'keys.tsx', 'templates.ts', 'feedback-dialog.tsx']) {
    const content = readFileSync(join(sourceRoot, 'features/portal', file), 'utf8');
    assert.doesNotMatch(content, /external-harness-and-safety|wechat-kiki-assistant/, `${file} must use new decoupled guide slugs`);
    assert.doesNotMatch(content, /my-little-codex/i, `${file} must not leak private repo names`);
    assert.doesNotMatch(content, /\p{Extended_Pictographic}/u, `${file} must contain zero UI emojis`);
  }

  // Verify backend portal_content.go invariants directly (swe-2 Published: false, 5 decoupled guides, zero Kimi hype)
  const portalContentGo = readFileSync(resolve(frontendRoot, '..', 'internal/server/biz/portal_content.go'), 'utf8');
  assert.match(portalContentGo, /Slug:\s*"swe-2"[\s\S]*?Published:\s*false/, 'swe-2 must have Published: false in DefaultPortalModelSeries()');
  assert.doesNotMatch(portalContentGo, /百万字|1M 超长|十几篇长综述/, 'portal_content.go must contain zero Kimi K3.1 Pro long-context hype');
  assert.doesNotMatch(portalContentGo, /角色：`?Kiki`?/, 'portal_content.go must bind 角色：小助理 rather than 角色：Kiki');
  assert.match(portalContentGo, /角色：小助理/, 'portal_content.go must mention 角色：小助理');
  assert.doesNotMatch(portalContentGo, /\p{Extended_Pictographic}/u, 'portal_content.go guides must contain zero emojis');
  for (const slug of ['why-kiki-and-rules', 'kiki-quickstart', 'codex-quickstart', 'translation-and-api', 'skills-and-wechat']) {
    assert.match(portalContentGo, new RegExp(`Slug:\\s*"${slug}"`), `portal_content.go must define decoupled guide ${slug}`);
  }
});

test('live AxonHub type="unknown" and generic OpenAI 10-format channels classify cleanly without false special buckets', () => {
  const genericOpenAI10 = [
    'openai/audio_speech',
    'openai/audio_transcriptions',
    'openai/audio_translations',
    'openai/chat_completions',
    'openai/embeddings',
    'openai/image_edit',
    'openai/image_generation',
    'openai/image_variation',
    'openai/moderations',
    'openai/video',
  ];
  const modelMap = new Map([
    ['gemini-4-neon', { id: 'gemini-4-neon', name: 'gemini-4-neon', type: 'unknown', developer: '', apiFormats: ['anthropic/messages'] }],
    ['gpt-6.2-sol', { id: 'gpt-6.2-sol', name: 'gpt-6.2-sol', type: 'unknown', developer: '', apiFormats: ['openai/responses'] }],
    ['deepseek-v4.1-flash', { id: 'deepseek-v4.1-flash', name: 'deepseek-v4.1-flash', type: 'unknown', developer: '', apiFormats: genericOpenAI10 }],
    ['typesafe/jev', { id: 'typesafe/jev', name: 'typesafe/jev', type: 'unknown', developer: '', apiFormats: genericOpenAI10 }],
    ['cloud-media', { id: 'cloud-media', name: 'cloud-media', type: 'unknown', developer: '', apiFormats: ['http/raw'] }],
  ]);

  // Wire format badges drop OpenAI auxiliary noise when chat_completions is present
  assert.deepEqual(formatApiFormatLabels(genericOpenAI10, 'unknown'), ['Chat Completions']);
  assert.deepEqual(formatApiFormatLabels(['anthropic/messages'], 'unknown'), ['Messages']);
  assert.deepEqual(formatApiFormatLabels(['openai/responses'], 'unknown'), ['Responses']);
  assert.deepEqual(formatApiFormatLabels(['http/raw'], 'unknown'), ['Raw HTTP']);

  // Family classification under type="unknown"
  const mkSeries = (slug, models) => ({
    slug,
    title: slug,
    subtitle: '',
    badge: '',
    models,
    whenToUse: '',
    expectedQuota: '',
    availability: 'healthy',
    accountCount: 1,
    windows: [],
    updatedAt: null,
  });
  assert.equal(classifySeriesFamily(mkSeries('gemini-4-neon', ['gemini-4-neon']), modelMap), 'google');
  assert.equal(classifySeriesFamily(mkSeries('gpt-6.2-sol', ['gpt-6.2-sol']), modelMap), 'openai');
  assert.equal(classifySeriesFamily(mkSeries('deepseek-v4.1-flash', ['deepseek-v4.1-flash']), modelMap), 'open_coding');
  assert.equal(classifySeriesFamily(mkSeries('auto-typesafe-jev', ['typesafe/jev']), modelMap), 'special');
  assert.equal(classifySeriesFamily(mkSeries('live-cloud-media', ['cloud-media']), modelMap), 'special');

  // External-access policy & QuickStart templates under type="unknown"
  assert.equal(deriveModelAccessPolicy('gemini-4-neon', ['anthropic/messages'], 'unknown').accessTier, 'kiki_only');
  assert.deepEqual(accessTemplates({ id: 'gemini-4-neon', type: 'unknown', apiFormats: ['anthropic/messages'] }), []);

  assert.equal(deriveModelAccessPolicy('gpt-6.2-sol', ['openai/responses'], 'unknown').accessTier, 'codex_harness');
  assert.deepEqual(
    accessTemplates({ id: 'gpt-6.2-sol', type: 'unknown', apiFormats: ['openai/responses'] }).map((t) => t.id),
    ['codex']
  );

  assert.equal(deriveModelAccessPolicy('deepseek-v4.1-flash', genericOpenAI10, 'unknown').accessTier, 'api_allowed');
  assert.deepEqual(
    accessTemplates({ id: 'deepseek-v4.1-flash', type: 'unknown', apiFormats: genericOpenAI10 }).map((t) => t.id),
    ['claude-code-dsh', 'opencode-compatible', 'translate-config', 'chat', 'chat-curl']
  );

  assert.equal(deriveModelAccessPolicy('typesafe/jev', genericOpenAI10, 'unknown').accessTier, 'internal_auto');
  assert.equal(deriveModelAccessPolicy('cloud-media', ['http/raw'], 'unknown').accessTier, 'cloud_media');
});

test('PortalMarkdown renders GFM pipe tables as semantic HTML tables while blocking XSS inside cells', () => {
  const md = [
    '## 参数速查',
    '',
    '| 参数项 | 填写内容 | 链接 |',
    '| --- | --- | --- |',
    '| 接口地址 | `https://api.zjuam.art/v1` | [安全链接](https://kiki.zjuam.art) |',
    '| 危险输入 | <script>alert(9)</script> | [bad](javascript:alert(10)) |',
  ].join('\n');
  const html = renderMarkdown(md);
  assert.match(html, /<table\b/);
  assert.match(html, /<thead\b/);
  assert.match(html, /<tbody\b/);
  assert.match(html, /https:\/\/api\.zjuam\.art\/v1/);
  assert.doesNotMatch(html, /<script\b/i);
  assert.doesNotMatch(html, /javascript:/i);
});

test('Cognition / SWE family classifies both SWE-2 and SWE-2.1, applying 2026-12-19 cutoff badge only to SWE-2.1', () => {
  const promo = '限时提供至 2026-12-19';
  const series = annotatePortalSeries(
    [
      {
        slug: 'swe-2',
        title: 'SWE-2',
        subtitle: '高速代码库定位与多文件检索底座',
        badge: '高速检索',
        models: ['swe-2'],
        whenToUse: '原版高速代码定位与多文件检索底座',
        expectedQuota: '共享工程池',
        availability: 'healthy',
        autoDiscovered: false,
        windows: [],
        nextResetAt: null,
        updatedAt: null,
      },
      {
        slug: 'swe-2-1',
        title: 'SWE-2.1',
        subtitle: '多文件代码库定位与快速修补',
        badge: '工程专精',
        models: ['swe-2.1'],
        whenToUse: '多文件代码库定位',
        expectedQuota: '共享工程池',
        availability: 'healthy',
        autoDiscovered: false,
        windows: [],
        nextResetAt: null,
        updatedAt: null,
      },
    ],
    { swe21LimitedFree: promo }
  );

  assert.equal(classifySeriesFamily(series[0]), 'cognition_swe');
  assert.equal(series[0].badge, '高速检索');
  assert.equal(classifySeriesFamily(series[1]), 'cognition_swe');
  assert.equal(series[1].badge, promo);

  const grouped = groupModelSeries(series, 'family');
  assert.equal(grouped.length, 1);
  assert.equal(grouped[0].key, 'cognition_swe');
  assert.equal(grouped[0].labelKey, 'portal.modelGroups.familyCognitionSwe');
  assert.deepEqual(
    grouped[0].items.map((i) => i.slug),
    ['swe-2', 'swe-2-1']
  );
});

test('Portal profile exposes self-service lab group switcher with whitelisted ren-group/cao-group options and bilingual i18n', () => {
  const profileSource = readFileSync(join(sourceRoot, 'features/portal/profile.tsx'), 'utf8');
  const layoutSource = readFileSync(join(sourceRoot, 'features/portal/layout.tsx'), 'utf8');
  const spineSource = readFileSync(join(sourceRoot, 'features/portal/onboarding-spine.tsx'), 'utf8');
  const dataSource = readFileSync(join(sourceRoot, 'features/portal/data.ts'), 'utf8');
  const zhPortal = JSON.parse(readFileSync(join(sourceRoot, 'locales/zh-CN/portal.json'), 'utf8'));
  const enPortal = JSON.parse(readFileSync(join(sourceRoot, 'locales/en/portal.json'), 'utf8'));

  assert.match(dataSource, /UPDATE_LAB_GROUP_MUTATION/);
  assert.match(dataSource, /updateLabGroup\(labGroup: \$labGroup\)/);
  assert.match(profileSource, /profile-lab-group-form/);
  assert.match(profileSource, /profile-lab-group-ren/);
  assert.match(profileSource, /profile-lab-group-cao/);
  assert.match(profileSource, /profile-lab-group-save/);
  assert.match(profileSource, /user\?\.accessMode === 'portal' && !user\?\.isOwner/);
  assert.match(layoutSource, /sidebar-lab-group-link/);
  assert.match(spineSource, /subscription-lab-group-link/);

  for (const key of [
    'portal.labGroupTitle',
    'portal.labGroupDesc',
    'portal.labGroupKeepKeyHint',
    'portal.labGroupSave',
    'portal.labGroupSaved',
    'portal.labGroupChangeAction',
    'portal.labGroupSwitchHint',
  ]) {
    assert.ok(typeof zhPortal[key] === 'string' && zhPortal[key].trim().length > 0, `missing zh-CN key ${key}`);
    assert.ok(typeof enPortal[key] === 'string' && enPortal[key].trim().length > 0, `missing en key ${key}`);
  }
});

test('Portal admin usage guards, self-key exclusion math, daily re-bucketing, and bilingual i18n', () => {
  const { canAccessPortalAdminUsage, canAccessPortalAdminFeedback } = load('features/portal/entry.ts');
  const {
    computeEffectiveDailySeries,
    computeModelLeaderboard,
    computeUsageSummary,
    formatCompactTokens,
    resolveEffectiveBucket,
    toggleRawKeySelfOverride,
  } = load('features/portal/admin-usage-api.ts');

  // Strict RBAC guard: portal accounts NEVER pass even if scopes somehow look broad.
  assert.equal(
    canAccessPortalAdminUsage({ id: '1', email: 's@zju.edu.cn', firstName: 'A', lastName: 'B', isOwner: false, accessMode: 'portal', preferLanguage: 'zh-CN', scopes: ['*'], roles: [], projects: [] }),
    false
  );
  assert.equal(
    canAccessPortalAdminFeedback({ id: '1', email: 's@zju.edu.cn', firstName: 'A', lastName: 'B', isOwner: false, accessMode: 'portal', preferLanguage: 'zh-CN', scopes: ['*'], roles: [], projects: [] }),
    false
  );
  assert.equal(
    canAccessPortalAdminUsage({ id: '2', email: 'admin@xter.org', firstName: 'N', lastName: 'L', isOwner: true, accessMode: 'legacy', preferLanguage: 'zh-CN', scopes: [], roles: [], projects: [] }),
    true
  );
  assert.equal(
    canAccessPortalAdminUsage({ id: '3', email: 'viewer@xter.org', firstName: 'V', lastName: 'W', isOwner: false, accessMode: 'legacy', preferLanguage: 'zh-CN', scopes: ['read_dashboard'], roles: [], projects: [] }),
    true
  );
  assert.equal(
    canAccessPortalAdminUsage({ id: '4', email: 'plain@xter.org', firstName: 'P', lastName: 'L', isOwner: false, accessMode: 'legacy', preferLanguage: 'zh-CN', scopes: [], roles: [], projects: [] }),
    false
  );

  const items = [
    {
      id: 'user:10',
      kind: 'portal_user',
      defaultBucket: 'portal_member',
      displayName: '肖健',
      subtitle: 'xiao@zju.edu.cn',
      cohort: 'ren-group',
      groupLabel: '任老师组',
      status: 'activated',
      userId: 10,
      keyCount: 1,
      requests: 120,
      uncachedInputTokens: 100_000_000,
      cachedInputTokens: 480_000_000,
      outputTokens: 22_000_000,
      totalTokens: 602_000_000,
      cacheHitRate: 0.827,
      models: [{ modelId: 'gemini-4-neon', requests: 120, uncachedInputTokens: 100_000_000, cachedInputTokens: 480_000_000, outputTokens: 22_000_000, totalTokens: 602_000_000, cacheHitRate: 0.827 }],
    },
    {
      id: 'user:11',
      kind: 'portal_user',
      defaultBucket: 'portal_member',
      displayName: '未活跃同学',
      subtitle: 'zero@zju.edu.cn',
      cohort: 'cao-group',
      groupLabel: '共享组',
      status: 'activated',
      userId: 11,
      keyCount: 1,
      requests: 0,
      uncachedInputTokens: 0,
      cachedInputTokens: 0,
      outputTokens: 0,
      totalTokens: 0,
      cacheHitRate: 0,
      models: [],
    },
    {
      id: 'key:8',
      kind: 'raw_key',
      defaultBucket: 'external_raw',
      displayName: '付费key1',
      subtitle: '#8 · Default',
      groupLabel: 'Default',
      status: 'enabled',
      keyId: 8,
      keyCount: 1,
      requests: 200,
      uncachedInputTokens: 200_000_000,
      cachedInputTokens: 600_000_000,
      outputTokens: 43_000_000,
      totalTokens: 843_000_000,
      cacheHitRate: 0.75,
      models: [{ modelId: 'gpt-6.2-sol', requests: 200, uncachedInputTokens: 200_000_000, cachedInputTokens: 600_000_000, outputTokens: 43_000_000, totalTokens: 843_000_000, cacheHitRate: 0.75 }],
    },
    {
      id: 'key:6',
      kind: 'raw_key',
      defaultBucket: 'self_raw',
      displayName: '付费key',
      subtitle: '#6 · Default',
      groupLabel: 'Default',
      status: 'enabled',
      keyId: 6,
      keyCount: 1,
      requests: 900,
      uncachedInputTokens: 1_000_000_000,
      cachedInputTokens: 8_000_000_000,
      outputTokens: 400_000_000,
      totalTokens: 9_400_000_000,
      cacheHitRate: 0.889,
      models: [{ modelId: 'gemini-4-carbon', requests: 900, uncachedInputTokens: 1_000_000_000, cachedInputTokens: 8_000_000_000, outputTokens: 400_000_000, totalTokens: 9_400_000_000, cacheHitRate: 0.889 }],
    },
  ];

  const emptyOverrides = { addedSelfKeyIds: [], removedSelfKeyIds: [] };
  const summaryExcluded = computeUsageSummary(
    [
      ...items,
      // Deleted historical portal member with past traffic must not inflate registeredPortalMembers.
      {
        id: 'user:99',
        kind: 'portal_user',
        defaultBucket: 'portal_member',
        displayName: '已删成员',
        subtitle: 'deleted@zju.edu.cn',
        cohort: 'ren-group',
        groupLabel: '任老师组',
        status: 'deleted',
        userId: 99,
        keyCount: 1,
        requests: 0,
        uncachedInputTokens: 0,
        cachedInputTokens: 0,
        outputTokens: 0,
        totalTokens: 0,
        cacheHitRate: 0,
        models: [],
      },
    ],
    emptyOverrides,
    true
  );
  assert.equal(summaryExcluded.total.totalTokens, 602_000_000 + 843_000_000);
  assert.equal(summaryExcluded.excludedSelfKeyCount, 1);
  assert.equal(summaryExcluded.excludedSelfTokens, 9_400_000_000);
  assert.equal(summaryExcluded.registeredPortalMembers, 2);
  assert.equal(summaryExcluded.activePortalMembers, 1);
  assert.equal(summaryExcluded.inactivePortalMembers, 1);

  const summaryAll = computeUsageSummary(items, emptyOverrides, false);
  assert.equal(summaryAll.total.totalTokens, 602_000_000 + 843_000_000 + 9_400_000_000);

  // Move external raw key #8 into self_raw and check both bucket and daily series re-bucketing.
  const customOverrides = toggleRawKeySelfOverride(items[2], emptyOverrides);
  assert.equal(resolveEffectiveBucket(items[2], customOverrides), 'self_raw');
  const shiftedDaily = computeEffectiveDailySeries(
    [{ date: '2026-11-30', portalRequests: 120, portalTokens: 602_000_000, portalOutputTokens: 22_000_000, externalRawRequests: 200, externalRawTokens: 843_000_000, externalRawOutputTokens: 43_000_000, selfRawRequests: 900, selfRawTokens: 9_400_000_000, selfRawOutputTokens: 400_000_000 }],
    [{ date: '2026-11-30', keyId: 8, requests: 200, outputTokens: 43_000_000, totalTokens: 843_000_000 }],
    items,
    customOverrides
  );
  assert.equal(shiftedDaily[0].externalRawTokens, 0);
  assert.equal(shiftedDaily[0].selfRawTokens, 9_400_000_000 + 843_000_000);

  const models = computeModelLeaderboard(items.slice(0, 3));
  assert.equal(models[0].modelId, 'gpt-6.2-sol');
  assert.equal(models[1].modelId, 'gemini-4-neon');
  assert.equal(formatCompactTokens(9_400_000_000), '9.40B');
  assert.equal(formatCompactTokens(602_000_000), '602M');

  const zhPortal = JSON.parse(readFileSync(join(sourceRoot, 'locales/zh-CN/portal.json'), 'utf8'));
  const enPortal = JSON.parse(readFileSync(join(sourceRoot, 'locales/en/portal.json'), 'utf8'));
  const adminKeys = Object.keys(zhPortal).filter((k) => k.startsWith('portal.adminUsage.'));
  assert.ok(adminKeys.length >= 40, 'expected full portal.adminUsage i18n dictionary');
  for (const k of adminKeys) {
    assert.ok(typeof enPortal[k] === 'string' && enPortal[k].trim().length > 0, `missing en key ${k}`);
  }

  // Regression check: Relay global ID (`gid://axonhub/User/1`) and `/admin/auth/signin` GUID object
  // (`{ type: 'User', id: 1 }`) must safely match numeric portal identity (`id: 1`) without throwing.
  const authSource = readFileSync(join(sourceRoot, 'features/auth/data/auth.ts'), 'utf8');
  assert.match(authSource, /normalizeCachedUserID/);
  assert.match(authSource, /matchesCachedPortalIdentity/);
  assert.match(authSource, /cachedID\.endsWith\(`\/\$\{numericID\}`\)/);
  assert.match(authSource, /staleTime:\s*30_000/);
});

test('personal model quota glob matching, Monday reset formatting, multi-window, boost, and zero-render for unlimited models', () => {
  const {
    matchModelQuotaPattern,
    matchPersonalQuotasForModel,
    matchPersonalQuotasForSeries,
    getPersonalQuotaDimensions,
    formatQuotaCompactNumber,
    formatPersonalQuotaResetLabel,
    formatPersonalQuotaBoostLabel,
  } = load('features/portal/portal-helpers.ts');
  const {
    apiKeyModelQuotaSchema,
    apiKeyModelQuotaUsageSchema,
    APIKEY_MODEL_QUOTA_USAGE_FIELDS,
    sanitizeModelQuotasForSubmit,
    formatAdminCompactTokens,
  } = load('features/apikeys/data/model-quota-schema.ts');
  const portalDataSource = readFileSync(join(sourceRoot, 'features/portal/data.ts'), 'utf8');
  const zhPortal = JSON.parse(readFileSync(join(sourceRoot, 'locales/zh-CN/portal.json'), 'utf8'));
  const enPortal = JSON.parse(readFileSync(join(sourceRoot, 'locales/en/portal.json'), 'utf8'));
  const zhQuotas = JSON.parse(readFileSync(join(sourceRoot, 'locales/zh-CN/quotas.json'), 'utf8'));
  const enQuotas = JSON.parse(readFileSync(join(sourceRoot, 'locales/en/quotas.json'), 'utf8'));

  const makeT = (dict) => (key, vars = {}) => {
    const raw = dict[key] ?? key;
    return raw.replace(/\{\{(\w+)\}\}/g, (_, k) => String(vars[k] ?? ''));
  };
  const tZh = makeT({ ...zhPortal, ...zhQuotas });
  const tEn = makeT({ ...enPortal, ...enQuotas });

  // 1. Exact, wildcard (* / ?), and path.Match bracket ([...]) matching align with backend rules
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-5-5'), true);
  assert.equal(matchModelQuotaPattern('Claude-Opus-5-5', 'claude-opus-*'), true);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-?-?'), true);
  assert.equal(matchModelQuotaPattern('provider/claude-opus-5-5', '*claude-opus*'), true);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-[45]-*'), true);
  assert.equal(matchModelQuotaPattern('claude-opus-4-1', 'claude-opus-[45]-*'), true);
  assert.equal(matchModelQuotaPattern('claude-opus-3-5', 'claude-opus-[45]-*'), false);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-[^3]-*'), true);
  assert.equal(matchModelQuotaPattern('claude-opus-3-5', 'claude-opus-[^3]-*'), false);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-[1-5]-*'), true);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-['), false);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-[]-*'), false);
  assert.equal(matchModelQuotaPattern('claude-opus-5-5', 'claude-opus-[5-4]-*'), false);
  assert.equal(matchModelQuotaPattern('gemini-4-neon', 'claude-opus-*'), false);
  assert.equal(matchModelQuotaPattern('swe-2.1', 'claude-opus-5-5'), false);

  const nowMs = Date.parse('2026-12-09T12:00:00+08:00');
  const quotas = [
    {
      keyID: 101,
      keyName: 'Kiki 主力 Key',
      label: 'Opus 每周限额',
      mode: 'enforce',
      modelIDs: ['claude-opus-*'],
      requests: null,
      totalTokens: 50_000_000,
      cost: null,
      usedRequests: 142,
      usedTokens: 18_500_000,
      usedCost: '0',
      periodType: 'calendar_duration',
      periodUnit: 'week',
      periodValue: null,
      windowStart: '2026-12-07T00:00:00+08:00',
      resetAt: '2026-12-14T00:00:00+08:00',
      boostExpiresAt: null,
    },
    {
      keyID: 101,
      keyName: 'Kiki 主力 Key',
      label: 'Opus 每日爆发限额',
      mode: 'enforce',
      modelIDs: ['claude-opus-5-5'],
      requests: 200,
      totalTokens: 50_000_000,
      cost: null,
      usedRequests: 215,
      usedTokens: 52_100_000,
      usedCost: '0',
      periodType: 'past_duration',
      periodUnit: 'day',
      periodValue: 7,
      windowStart: '2026-12-02T12:00:00+08:00',
      resetAt: null,
      boostExpiresAt: '2026-12-15T23:59:00+08:00',
    },
    {
      keyID: 102,
      keyName: 'Shadow Key',
      label: 'Shadow should be ignored',
      mode: 'shadow',
      modelIDs: ['gemini-4-neon'],
      requests: 100,
      totalTokens: null,
      cost: null,
      usedRequests: 10,
      usedTokens: 0,
      usedCost: '0',
      periodType: 'all_time',
      periodUnit: '',
      periodValue: null,
      windowStart: null,
      resetAt: null,
      boostExpiresAt: null,
    },
  ];

  // 2. Bounded model returns both matching windows; unlimited models return zero matches
  const opusMatched = matchPersonalQuotasForModel('claude-opus-5-5', quotas);
  assert.equal(opusMatched.length, 2);
  assert.deepEqual(matchPersonalQuotasForSeries(['gemini-4-neon'], quotas), []);
  assert.deepEqual(matchPersonalQuotasForSeries(['swe-2.1'], quotas), []);
  assert.deepEqual(matchPersonalQuotasForSeries(['claude-opus-5-5'], []), []);

  // 2b. excludedModelIDs prevents overridden/exempted models from rendering inherited project wildcard caps
  assert.match(portalDataSource, /PERSONAL_MODEL_QUOTA_FIELDS\s*=\s*`[^`]*\bexcludedModelIDs\b[^`]*`/);
  assert.match(APIKEY_MODEL_QUOTA_USAGE_FIELDS, /\bexcludedModelIDs\b/);

  const projectOpusWildcardWithExclusion = {
    ...quotas[0],
    label: 'Project Opus 50M',
    modelIDs: ['claude-opus-*'],
    excludedModelIDs: ['claude-opus-5-5'],
    totalTokens: 50_000_000,
  };
  // Unlimited exemption scenario: only excluded project wildcard exists -> zero cards for claude-opus-5-5
  assert.deepEqual(matchPersonalQuotasForModel('claude-opus-5-5', [projectOpusWildcardWithExclusion]), []);
  assert.deepEqual(matchPersonalQuotasForSeries(['claude-opus-5-5'], [projectOpusWildcardWithExclusion]), []);
  // Sibling non-excluded model still matches the project wildcard rule
  assert.equal(matchPersonalQuotasForModel('claude-opus-4-1', [projectOpusWildcardWithExclusion]).length, 1);
  assert.equal(matchPersonalQuotasForSeries(['claude-opus-5-5', 'claude-opus-4-1'], [projectOpusWildcardWithExclusion]).length, 1);

  // Key override scenario: Project 50M (excludes claude-opus-5-5) + Key 200M (claude-opus-5-5)
  const keyOpus200M = {
    ...quotas[0],
    label: 'Key Opus 200M',
    modelIDs: ['claude-opus-5-5'],
    excludedModelIDs: [],
    totalTokens: 200_000_000,
  };
  const overrideMatches = matchPersonalQuotasForModel('claude-opus-5-5', [projectOpusWildcardWithExclusion, keyOpus200M]);
  assert.equal(overrideMatches.length, 1);
  assert.equal(overrideMatches[0].label, 'Key Opus 200M');
  const overrideSeriesMatches = matchPersonalQuotasForSeries(['claude-opus-5-5'], [projectOpusWildcardWithExclusion, keyOpus200M]);
  assert.equal(overrideSeriesMatches.length, 1);
  assert.equal(overrideSeriesMatches[0].label, 'Key Opus 200M');

  // 2c. Schema defensive compatibility for legacy mode: '' / null and decimal cost strings
  const parsedEmptyMode = apiKeyModelQuotaSchema.parse({
    modelIDs: ['claude-opus-5-5'],
    unlimited: true,
    mode: '',
    quota: null,
  });
  assert.equal(parsedEmptyMode.unlimited, true);
  assert.equal(parsedEmptyMode.mode, null);

  const parsedNullMode = apiKeyModelQuotaSchema.parse({
    modelIDs: ['claude-opus-5-5'],
    unlimited: true,
    mode: null,
    quota: null,
  });
  assert.equal(parsedNullMode.unlimited, true);
  assert.equal(parsedNullMode.mode, null);

  const parsedDecimalRule = apiKeyModelQuotaSchema.parse({
    modelIDs: ['gpt-6.2-sol'],
    unlimited: false,
    mode: 'enforce',
    quota: {
      requests: null,
      totalTokens: null,
      cost: '10.5',
      period: { type: 'calendar_duration', calendarDuration: { unit: 'week' }, pastDuration: null },
      tokenWeights: { input: '1', output: '5', cacheRead: '.1', cacheWrite: '' },
    },
    boost: { requests: null, totalTokens: null, cost: '.5', expiresAt: null },
  });
  assert.equal(parsedDecimalRule.quota.cost, 10.5);
  assert.equal(parsedDecimalRule.quota.tokenWeights.cacheRead, 0.1);
  assert.equal(parsedDecimalRule.quota.tokenWeights.cacheWrite, null);
  assert.equal(parsedDecimalRule.boost.cost, 0.5);

  const parsedUsage = apiKeyModelQuotaUsageSchema.parse({
    source: 'project',
    profileName: 'Default',
    label: 'Project Opus 50M',
    mode: 'enforce',
    modelIDs: ['claude-opus-*'],
    excludedModelIDs: ['claude-opus-5-5'],
    quota: {
      requests: null,
      totalTokens: 50_000_000,
      cost: null,
      period: { type: 'calendar_duration', calendarDuration: { unit: 'week' }, pastDuration: null },
      tokenWeights: null,
    },
    window: { start: '2026-12-07T00:00:00Z', end: '2026-12-14T00:00:00Z' },
    usage: { requestCount: 10, totalTokens: 1000, totalCost: 0 },
    boostExpiresAt: null,
  });
  assert.deepEqual(parsedUsage.excludedModelIDs, ['claude-opus-5-5']);

  // 3. Compact token formatting and dimension status (normal vs exhausted)
  assert.equal(formatQuotaCompactNumber(18_500_000), '18.5M');
  assert.equal(formatQuotaCompactNumber(50_000_000), '50M');
  assert.equal(formatQuotaCompactNumber(52_100_000), '52.1M');
  assert.equal(formatAdminCompactTokens(50_000_000), '50M');

  const weeklyDims = getPersonalQuotaDimensions(opusMatched[0]);
  assert.equal(weeklyDims.length, 1);
  assert.equal(weeklyDims[0].exhausted, false);
  assert.equal(weeklyDims[0].warning, false);

  const dualDims = getPersonalQuotaDimensions(opusMatched[1]);
  assert.equal(dualDims.length, 2);
  assert.equal(dualDims[0].exhausted, true);
  assert.equal(dualDims[1].exhausted, true);

  // 4. Reset schedule & temporary boost labels (Monday 00:00 & rolling 7d)
  const zhWeeklyReset = formatPersonalQuotaResetLabel(opusMatched[0], nowMs, 'zh', tZh, 'Asia/Shanghai');
  assert.match(zhWeeklyReset, /周一 00:00 重置/);
  assert.match(zhWeeklyReset, /4天 12时后/);
  const enWeeklyReset = formatPersonalQuotaResetLabel(opusMatched[0], nowMs, 'en', tEn, 'Asia/Shanghai');
  assert.match(enWeeklyReset, /Resets Mon 00:00/);
  assert.match(enWeeklyReset, /in 4d 12h/);

  const zhRolling = formatPersonalQuotaResetLabel(opusMatched[1], nowMs, 'zh', tZh, 'Asia/Shanghai');
  assert.equal(zhRolling, '近 7 天滚动');
  const enRolling = formatPersonalQuotaResetLabel(opusMatched[1], nowMs, 'en', tEn, 'Asia/Shanghai');
  assert.equal(enRolling, 'Rolling 7 d');

  const activeBoostZh = formatPersonalQuotaBoostLabel(opusMatched[1].boostExpiresAt, nowMs, 'zh', tZh, 'Asia/Shanghai');
  assert.equal(activeBoostZh, '含临时加额，至 12-15 23:59');
  assert.equal(formatPersonalQuotaBoostLabel('2026-12-01T00:00:00+08:00', nowMs, 'zh', tZh, 'Asia/Shanghai'), null);

  // 5. Admin payload sanitizer enforces unlimited mutual exclusion and strips empty boost/tokenWeights
  const sanitizedKeyRules = sanitizeModelQuotasForSubmit(
    [
      {
        label: '  Exempt Opus  ',
        modelIDs: [' claude-opus-5-5 '],
        unlimited: true,
        mode: 'shadow',
        quota: { requests: 10, totalTokens: null, cost: null, period: { type: 'all_time' } },
        boost: { requests: 5, totalTokens: null, cost: null, expiresAt: null },
      },
      {
        label: 'Weekly Cap',
        modelIDs: ['claude-opus-*'],
        unlimited: false,
        mode: 'enforce',
        quota: {
          requests: null,
          totalTokens: 50_000_000,
          cost: null,
          period: { type: 'calendar_duration', calendarDuration: { unit: 'week' }, pastDuration: null },
          tokenWeights: { input: null, output: null, cacheRead: null, cacheWrite: null },
        },
        boost: { requests: null, totalTokens: null, cost: null, expiresAt: null },
      },
    ],
    true
  );
  assert.equal(sanitizedKeyRules[0].unlimited, true);
  assert.equal(sanitizedKeyRules[0].quota, null);
  assert.equal(sanitizedKeyRules[0].boost, null);
  assert.equal(sanitizedKeyRules[0].mode, 'enforce');
  assert.equal(sanitizedKeyRules[1].quota.tokenWeights, null);
  assert.equal(sanitizedKeyRules[1].boost, null);

  // 6. Verify Admin locale parity for new apikeys keys
  const zhApiKeys = JSON.parse(readFileSync(join(sourceRoot, 'locales/zh-CN/apikeys.json'), 'utf8'));
  const enApiKeys = JSON.parse(readFileSync(join(sourceRoot, 'locales/en/apikeys.json'), 'utf8'));
  assert.deepEqual(Object.keys(zhApiKeys).sort(), Object.keys(enApiKeys).sort(), 'apikeys.json zh-CN/en parity');
  assert.ok(zhApiKeys['apikeys.profiles.quotaUnitWeek']);
  assert.ok(enApiKeys['apikeys.profiles.quotaUnitWeek']);
});


