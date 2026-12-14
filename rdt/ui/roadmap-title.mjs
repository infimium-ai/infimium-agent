export function roadmapTitle(request) {
  const firstLine=String(request).trim().split(/\n/)[0];
  const sentence=firstLine.match(/^.*?[.!?](?:\s|$)/)?.[0].trim()??firstLine;
  return sentence.length<=160?sentence:`${sentence.slice(0,157).trimEnd()}...`;
}
