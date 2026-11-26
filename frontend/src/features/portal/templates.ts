import type { PortalModel } from './data';
import { buildCodexConfigToml, deriveModelAccessPolicy } from './portal-helpers';

export interface AccessTemplate {
  id: string;
  label: string;
  language: 'python' | 'bash' | 'toml';
  code: (base: string, model: string, secret: string) => string;
}

const quote = (value: string) => `'${value.replace(/'/g, `'"'"'`)}'`;
const curl =
  (path: string, body: (model: string) => unknown): AccessTemplate['code'] =>
  (base, model, secret) =>
    `curl ${quote(base + path)} \\\n  -H ${quote('Authorization: Bearer ' + secret)} \\\n  -H 'Content-Type: application/json' \\\n  -d ${quote(JSON.stringify(body(model), null, 2))}`;

const codexCliTemplate = (): AccessTemplate => ({
  id: 'codex',
  label: 'OpenAI Codex 桌面端 / CLI (config.toml)',
  language: 'toml',
  code: (base, model, secret) => buildCodexConfigToml(base, model, secret, 'bearer'),
});

const claudeCodeHarnessTemplate = (): AccessTemplate => ({
  id: 'claude-code-dsh',
  label: 'Claude Code / DSH (Anthropic Messages 协议)',
  language: 'bash',
  code: (base, model, secret) => {
    const cleanBase = base.replace(/\/+$/, '').replace(/\/v1$/i, '');
    return [
      '# 推荐：独立终端启动（免覆盖本机原有 Claude 官方登录）',
      `export ANTHROPIC_BASE_URL=${JSON.stringify(cleanBase)}`,
      `export ANTHROPIC_AUTH_TOKEN=${JSON.stringify(secret)}`,
      `export ANTHROPIC_MODEL=${JSON.stringify(model)}`,
      'claude',
      '',
      '# Windows PowerShell 独立终端启动：',
      `# $env:ANTHROPIC_BASE_URL = ${JSON.stringify(cleanBase)}`,
      `# $env:ANTHROPIC_AUTH_TOKEN = ${JSON.stringify(secret)}`,
      `# $env:ANTHROPIC_MODEL = ${JSON.stringify(model)}; claude`,
      '',
      '# 写入 ~/.claude/settings.json ("env") 或 DSH：',
      `# "ANTHROPIC_BASE_URL": ${JSON.stringify(cleanBase)},`,
      `# "ANTHROPIC_AUTH_TOKEN": ${JSON.stringify(secret)},`,
      `# "ANTHROPIC_MODEL": ${JSON.stringify(model)}`,
    ].join('\n');
  },
});

const openCodeCompatibleTemplate = (): AccessTemplate => ({
  id: 'opencode-compatible',
  label: 'OpenCode / Cline / Roo Code (OpenAI 兼容接口)',
  language: 'toml',
  code: (base, model, secret) => {
    const cleanBase = base.replace(/\/+$/, '');
    const v1URL = cleanBase.endsWith('/v1') ? cleanBase : `${cleanBase}/v1`;
    return [
      '# OpenCode / Cline / Roo Code 标准 OpenAI 兼容参数',
      `base_url = ${JSON.stringify(v1URL)}`,
      `api_key = ${JSON.stringify(secret)}`,
      `model = ${JSON.stringify(model)}`,
    ].join('\n');
  },
});

const translateParamsTemplate = (): AccessTemplate => ({
  id: 'translate-config',
  label: '沉浸式翻译 / Zotero 参数速查',
  language: 'toml',
  code: (base, model, secret) => {
    const cleanBase = base.replace(/\/+$/, '');
    return [
      '# 沉浸式翻译 / Zotero 标准参数（仅限 deepseek-v4.1-flash）',
      `base_url = ${JSON.stringify(cleanBase + '/v1')}`,
      `endpoint = ${JSON.stringify(cleanBase + '/v1/chat/completions')}`,
      `api_key = ${JSON.stringify(secret)}`,
      `model = ${JSON.stringify(model)}`,
    ].join('\n');
  },
});

const openAIChatSdkTemplate = (): AccessTemplate => ({
  id: 'chat',
  label: 'OpenAI Chat SDK (Python)',
  language: 'python',
  code: (base, model, secret) =>
    `from openai import OpenAI\n\nclient = OpenAI(api_key=${JSON.stringify(secret)}, base_url=${JSON.stringify(base + '/v1')})\nresult = client.chat.completions.create(\n    model=${JSON.stringify(model)},\n    messages=[{"role": "user", "content": "Hello"}],\n)\nprint(result.choices[0].message.content)`,
});

const openAIChatCurlTemplate = (): AccessTemplate => ({
  id: 'chat-curl',
  label: 'cURL (/v1/chat/completions)',
  language: 'bash',
  code: curl('/v1/chat/completions', (m) => ({
    model: m,
    messages: [{ role: 'user', content: 'Hello' }],
  })),
});

export function accessTemplates(model: Pick<PortalModel, 'type' | 'apiFormats'> & { id?: string }): AccessTemplate[] {
  const formats = model.apiFormats;
  const templates: AccessTemplate[] = [];

  // Enforce strict channel-based surface boundaries whenever a concrete chat/unknown model ID is known.
  const isChatOrUnknown = model.type === 'chat' || model.type === 'unknown' || !model.type;
  if (isChatOrUnknown && model.id) {
    const policy = deriveModelAccessPolicy(model.id, formats, model.type);
    const surfaces = policy.supportedSurfaces;
    if (policy.accessTier === 'kiki_only') {
      // AGY high-risk-control models (Gemini 4 / Claude Opus 5.5) accept Kiki client only: never emit external harness or raw API templates.
      return [];
    }
    const surfaceTemplates: AccessTemplate[] = [];
    if (surfaces.includes('codex') && (formats.includes('openai/responses') || formats.length === 0)) {
      surfaceTemplates.push(codexCliTemplate());
    }
    if (surfaces.includes('other_harness')) {
      surfaceTemplates.push(claudeCodeHarnessTemplate(), openCodeCompatibleTemplate());
    }
    if (
      surfaces.includes('api') &&
      (formats.includes('openai/chat_completions') || formats.includes('anthropic/messages') || formats.length === 0)
    ) {
      surfaceTemplates.push(translateParamsTemplate(), openAIChatSdkTemplate(), openAIChatCurlTemplate());
    }
    if (surfaces.length > 0) {
      return surfaceTemplates;
    }
  }

  if (formats.includes('typesafe/systemone') || formats.includes('commandcode/systemone'))
    templates.push({
      id: 'systemone',
      label: 'System One',
      language: 'bash',
      code: curl('/v1/systemone', (m) => ({
        model: m,
        state: 'This is a duplicate charge.',
        questions: { duplicate: { type: 'noul', instructions: 'Is this a duplicate charge?' } },
      })),
    });
  if (formats.includes('openai/decisions'))
    templates.push({
      id: 'decisions',
      label: 'Decisions',
      language: 'bash',
      code: curl('/v1/decisions', (m) => ({
        model: m,
        input: 'This is a duplicate charge.',
        questions: [{ type: 'predicate', instructions: 'Is this a duplicate charge?' }],
      })),
    });
  if (isChatOrUnknown) {
    if (formats.includes('openai/chat_completions')) templates.push(openAIChatSdkTemplate());
    if (formats.includes('openai/responses')) {
      templates.push({
        id: 'responses',
        label: 'Responses',
        language: 'bash',
        code: curl('/v1/responses', (m) => ({ model: m, input: 'Hello' })),
      });
      templates.push(codexCliTemplate());
    }
    if (formats.includes('anthropic/messages'))
      templates.push({
        id: 'anthropic',
        label: 'Anthropic',
        language: 'bash',
        code: curl('/anthropic/v1/messages', (m) => ({ model: m, max_tokens: 256, messages: [{ role: 'user', content: 'Hello' }] })),
      });
    if (formats.includes('gemini/contents'))
      templates.push({
        id: 'gemini',
        label: 'Gemini',
        language: 'bash',
        code: (base, m, secret) =>
          `curl ${quote(base + '/gemini/v1beta/models/' + encodeURIComponent(m) + ':generateContent')} \\\n  -H ${quote('Authorization: Bearer ' + secret)} \\\n  -H 'Content-Type: application/json' \\\n  -d '{"contents":[{"parts":[{"text":"Hello"}]}]}'`,
      });
  }
  if (model.type === 'embedding' && formats.includes('openai/embeddings'))
    templates.push({
      id: 'embedding',
      label: 'Embeddings',
      language: 'bash',
      code: curl('/v1/embeddings', (m) => ({ model: m, input: 'Hello' })),
    });
  else if (model.type === 'embedding' && formats.includes('jina/embeddings'))
    templates.push({
      id: 'embedding',
      label: 'Jina embeddings',
      language: 'bash',
      code: curl('/jina/v1/embeddings', (m) => ({ model: m, input: 'Hello' })),
    });
  if (model.type === 'rerank' && formats.includes('jina/rerank'))
    templates.push({
      id: 'rerank',
      label: 'Rerank',
      language: 'bash',
      code: curl('/v1/rerank', (m) => ({ model: m, query: 'How to connect?', documents: ['Use your personal key.', 'Contact support.'] })),
    });
  if (model.type === 'image_generation' && formats.includes('openai/image_generation'))
    templates.push({
      id: 'image',
      label: 'Images',
      language: 'bash',
      code: curl('/v1/images/generations', (m) => ({ model: m, prompt: 'A quiet mountain lake' })),
    });
  if (model.type === 'video_generation' && formats.includes('openai/video'))
    templates.push({
      id: 'video',
      label: 'Video',
      language: 'bash',
      code: curl('/v1/videos', (m) => ({ model: m, prompt: 'A quiet mountain lake' })),
    });
  else if (model.type === 'video_generation' && formats.includes('seedance/video'))
    templates.push({
      id: 'video',
      label: 'Seedance',
      language: 'bash',
      code: curl('/doubao/v3/contents/generations/tasks', (m) => ({
        model: m,
        content: [{ type: 'text', text: 'A quiet mountain lake' }],
      })),
    });
  return templates;
}
