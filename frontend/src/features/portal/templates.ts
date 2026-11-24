import type { PortalModel } from './data';
import { deriveModelAccessPolicy } from './portal-helpers';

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
  label: 'Codex CLI (~/.codex/config.toml)',
  language: 'toml',
  code: (base, model) =>
    `# ~/.codex/config.toml — 仅限 Codex CLI 交互使用，严禁裸 API 脚本跑批或破解用途\nmodel = ${JSON.stringify(model)}\nmodel_provider = "axonhub"\n\n[model_providers.axonhub]\nname = "AxonHub"\nbase_url = ${JSON.stringify(base + '/v1')}\nenv_key = "AXONHUB_API_KEY"\nwire_api = "responses"`,
});

const harnessEnvTemplate = (): AccessTemplate => ({
  id: 'harness-env',
  label: 'Agent Harness (Claude Code / Env)',
  language: 'bash',
  code: (base, model, secret) =>
    `# 仅限 Kiki / 合规编程 Agent Harness 交互使用，严禁 Python/curl 裸脚本调用\nexport ANTHROPIC_BASE_URL=${JSON.stringify(base)}\nexport ANTHROPIC_AUTH_TOKEN=${JSON.stringify(secret)}\nexport ANTHROPIC_MODEL=${JSON.stringify(model)}`,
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

  // Enforce strict anti-ban harness & external-API boundaries whenever a concrete chat/unknown model ID is known.
  const isChatOrUnknown = model.type === 'chat' || model.type === 'unknown' || !model.type;
  if (isChatOrUnknown && model.id) {
    const policy = deriveModelAccessPolicy(model.id, formats, model.type);
    if (policy.accessTier === 'kiki_only') {
      // Gemini pool has strict upstream client-fingerprint risk control: never emit raw curl/SDK scripts.
      return [];
    }
    if (policy.accessTier === 'codex_harness') {
      // GPT pool uses Responses wire format and is allowed only inside Kiki or Codex CLI (no raw curl batching).
      if (formats.includes('openai/responses') || formats.length === 0) {
        return [codexCliTemplate()];
      }
      return [];
    }
    if (policy.accessTier === 'harness_only') {
      // Claude / Kimi K3.1 / SWE pools are restricted to managed Agent Harnesses (no raw curl scripts).
      return [harnessEnvTemplate()];
    }
    if (policy.accessTier === 'api_allowed') {
      // DeepSeek V4.1 Flash is the sole model cleared for lightweight API / translation / connectivity tests.
      if (formats.includes('openai/chat_completions') || formats.includes('anthropic/messages') || formats.length === 0) {
        return [openAIChatSdkTemplate(), openAIChatCurlTemplate()];
      }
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
