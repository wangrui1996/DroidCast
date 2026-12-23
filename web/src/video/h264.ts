export interface ParsedH264AccessUnit {
  /** AVC length-prefixed access unit, suitable for WebCodecs. */
  data: Uint8Array;
  keyFrame: boolean;
  codec: string;
  description?: Uint8Array;
}

function findStartCode(data: Uint8Array, from: number): { index: number; length: number } | undefined {
  for (let i = from; i + 3 <= data.length; i += 1) {
    if (data[i] !== 0 || data[i + 1] !== 0) continue;
    if (data[i + 2] === 1) return { index: i, length: 3 };
    if (i + 4 <= data.length && data[i + 2] === 0 && data[i + 3] === 1) {
      return { index: i, length: 4 };
    }
  }
  return undefined;
}

export function splitAnnexB(data: Uint8Array): Uint8Array[] {
  const nals: Uint8Array[] = [];
  let start = findStartCode(data, 0);
  if (!start) throw new Error('H.264 packet is not Annex-B formatted');

  while (start) {
    const nalStart = start.index + start.length;
    const next = findStartCode(data, nalStart);
    let nalEnd = next?.index ?? data.length;

    // Annex-B byte-stream trailing_zero_8bits are not part of the NAL unit.
    while (nalEnd > nalStart && data[nalEnd - 1] === 0) nalEnd -= 1;
    if (nalEnd > nalStart) nals.push(data.slice(nalStart, nalEnd));
    start = next;
  }

  if (nals.length === 0) throw new Error('H.264 access unit contains no NAL units');
  return nals;
}

function makeAVCDescription(sps: Uint8Array, pps: Uint8Array): Uint8Array {
  if (sps.length < 4 || sps.length > 0xffff || pps.length > 0xffff) {
    throw new Error('Invalid H.264 SPS/PPS length');
  }

  const result = new Uint8Array(11 + sps.length + pps.length);
  let offset = 0;
  result[offset++] = 1;       // configurationVersion
  result[offset++] = sps[1];  // AVCProfileIndication
  result[offset++] = sps[2];  // profile_compatibility
  result[offset++] = sps[3];  // AVCLevelIndication
  result[offset++] = 0xff;    // 4-byte NAL length
  result[offset++] = 0xe1;    // one SPS
  result[offset++] = (sps.length >>> 8) & 0xff;
  result[offset++] = sps.length & 0xff;
  result.set(sps, offset);
  offset += sps.length;
  result[offset++] = 1;       // one PPS
  result[offset++] = (pps.length >>> 8) & 0xff;
  result[offset++] = pps.length & 0xff;
  result.set(pps, offset);
  return result;
}

function toAVCC(nals: Uint8Array[]): Uint8Array {
  const payloadNals = nals.filter(nal => {
    const type = nal[0] & 0x1f;
    return type !== 7 && type !== 8 && type !== 9; // SPS/PPS are in avcC; AUD is unnecessary.
  });

  const totalLength = payloadNals.reduce((sum, nal) => sum + 4 + nal.length, 0);
  const output = new Uint8Array(totalLength);
  const view = new DataView(output.buffer);
  let offset = 0;
  for (const nal of payloadNals) {
    view.setUint32(offset, nal.length, false);
    offset += 4;
    output.set(nal, offset);
    offset += nal.length;
  }
  return output;
}

export function parseH264AccessUnit(
  data: Uint8Array,
  cachedSps?: Uint8Array,
  cachedPps?: Uint8Array,
): ParsedH264AccessUnit & { sps?: Uint8Array; pps?: Uint8Array } {
  const nals = splitAnnexB(data);
  const sps = nals.find(nal => (nal[0] & 0x1f) === 7) ?? cachedSps;
  const pps = nals.find(nal => (nal[0] & 0x1f) === 8) ?? cachedPps;
  const keyFrame = nals.some(nal => (nal[0] & 0x1f) === 5);

  let codec = 'avc1.42E01E';
  let description: Uint8Array | undefined;
  if (sps && pps) {
    codec = `avc1.${[sps[1], sps[2], sps[3]]
      .map(value => value.toString(16).padStart(2, '0'))
      .join('')
      .toUpperCase()}`;
    description = makeAVCDescription(sps, pps);
  }

  return { data: toAVCC(nals), keyFrame, codec, description, sps, pps };
}
