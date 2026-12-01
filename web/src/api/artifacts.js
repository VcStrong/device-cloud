import { download, fetchBlob } from './http.js';
export const downloadArtifact = (a) => download(`/artifacts/${a.id}`, null, a.name || `artifact-${a.id}`);
export const artifactBlob = (id) => fetchBlob(`/artifacts/${id}`, { inline: 1 });
