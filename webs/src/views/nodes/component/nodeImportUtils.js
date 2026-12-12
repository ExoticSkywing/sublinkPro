export const MAX_NODE_UPLOAD_FILE_BYTES = 10 * 1024 * 1024;
export const ACCEPTED_NODE_FILE_EXTENSIONS = '.yaml,.yml,.conf,.txt,.list,.sub,.json';

/**
 * 检查字节序列是否包含明显二进制特征（允许 UTF-8 多字节字符，不误伤中文/Emoji）
 */
export function isLikelyBinaryBytes(bytes) {
  if (!bytes || bytes.length === 0) return false;
  const sampleLen = Math.min(bytes.length, 8192);
  let controlCount = 0;
  for (let i = 0; i < sampleLen; i += 1) {
    const b = bytes[i];
    if (b === 0) return true;
    if (b < 0x20 && b !== 9 && b !== 10 && b !== 12 && b !== 13) {
      controlCount += 1;
    }
  }
  return controlCount / sampleLen > 0.3;
}

/**
 * 判断文本是否为 Base64 编码的订阅内容（解码后含节点链接或 Clash proxies）
 */
export function isLikelyBase64Subscription(text) {
  const cleaned = String(text || '').replace(/\s+/g, '');
  if (cleaned.length < 16) return false;
  if (cleaned.includes('://')) return false;
  if (!/^[A-Za-z0-9+/_-]+={0,2}$/.test(cleaned)) return false;

  try {
    const normalized = cleaned.replace(/-/g, '+').replace(/_/g, '/');
    const padLen = (4 - (normalized.length % 4)) % 4;
    const decoded = atob(normalized + '='.repeat(padLen));
    return decoded.includes('://') || /(?:^|\n)\s*proxies\s*:/i.test(decoded);
  } catch {
    return false;
  }
}

/**
 * 识别上传文件或粘贴内容的配置格式
 * 返回: 'clash_yaml' | 'wireguard' | 'base64' | 'links'
 */
export function detectImportContentFormat(content, filename = '') {
  const text = String(content || '').trim();
  if (!text) return 'links';

  if (text.includes('[Interface]') && text.includes('[Peer]')) {
    return 'wireguard';
  }

  const lowerName = String(filename || '').toLowerCase();
  if (/^\s*proxies\s*:/m.test(text) || ((lowerName.endsWith('.yaml') || lowerName.endsWith('.yml')) && text.includes('proxies:'))) {
    return 'clash_yaml';
  }

  if (isLikelyBase64Subscription(text)) {
    return 'base64';
  }

  return 'links';
}

/**
 * 格式化文件体积显示
 */
export function formatImportFileSize(bytes) {
  const value = Number(bytes || 0);
  if (value < 1024) return `${value} B`;
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`;
  return `${(value / (1024 * 1024)).toFixed(2)} MB`;
}

/**
 * 将已上传文件列表与手动输入文本组装为待提交给 /v1/nodes/add 的独立负载
 */
export function buildImportPayloads(uploadedFiles = [], manualText = '') {
  const items = [];

  for (const file of uploadedFiles) {
    const trimmed = String(file?.content || '').trim();
    if (!trimmed) continue;
    const format = file.format || detectImportContentFormat(trimmed, file.name);
    if (format === 'clash_yaml' || format === 'wireguard' || format === 'base64') {
      items.push({
        payload: trimmed,
        label: file.name || format,
        isBulk: format !== 'wireguard'
      });
    } else {
      const lines = trimmed
        .split(/[\r\n,]/)
        .map((line) => line.trim())
        .filter(Boolean);
      for (const line of lines) {
        items.push({
          payload: line,
          label: file.name ? `${file.name}: ${line.slice(0, 64)}` : line,
          isBulk: false
        });
      }
    }
  }

  const manualTrimmed = String(manualText || '').trim();
  if (manualTrimmed) {
    const manualFormat = detectImportContentFormat(manualTrimmed);
    if (manualFormat === 'clash_yaml' || manualFormat === 'wireguard' || manualFormat === 'base64') {
      const labelMap = {
        clash_yaml: 'Clash YAML',
        wireguard: 'WireGuard',
        base64: 'Base64'
      };
      items.push({
        payload: manualTrimmed,
        label: labelMap[manualFormat],
        isBulk: manualFormat !== 'wireguard'
      });
    } else {
      const lines = manualTrimmed
        .split(/[\r\n,]/)
        .map((line) => line.trim())
        .filter(Boolean);
      for (const line of lines) {
        items.push({
          payload: line,
          label: line,
          isBulk: false
        });
      }
    }
  }

  return items;
}
