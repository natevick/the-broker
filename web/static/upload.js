import { apiUpload, ApiError } from "./api.js";
import { createQueue, uploadQuery } from "./uploadlib.js";

const queue = createQueue();

// uploadFile sends one file to the agent's machine and resolves with the server's
// record of it: { path, name, size, type }. Uploads run two at a time, the
// most the server accepts, so a burst of pasted files waits its turn.
export function uploadFile(file, signal) {
  return queue.add(async () => {
    const data = await apiUpload(`/api/chat/upload${uploadQuery(file.name)}`, file, signal);
    if (!data || !data.file || typeof data.file.path !== "string") throw new ApiError(502, "broker-web did not say where the file went");
    return data.file;
  });
}
