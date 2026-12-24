import { api, guard } from '$lib/api.js';
import type { AdminEdge } from '$lib/types.js';
import type { PageLoad } from './$types';

export const load: PageLoad = async ({ fetch, params }) => ({
	edge: await guard(api<AdminEdge>(`/admin/edges/${encodeURIComponent(params.id)}`, { fetch }))
});
