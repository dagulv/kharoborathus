import { listPosts, listCategories, selectedCategories } from '#lib/server/posts.js';
import type { PageServerLoad } from './$types';

export const load: PageServerLoad = async ({ url }) => {
	const selected = selectedCategories(url);
	const [posts, categories] = await Promise.all([
		listPosts(selected),
		listCategories().catch(() => null)
	]);
	return { posts, categories, selected };
};
