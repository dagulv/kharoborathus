-- Keep historical publications and their relationships for admin review.
-- A newly published revision starts with a fresh decision.
ALTER TABLE posts ADD COLUMN editorial_review jsonb;
CREATE VIEW public_posts AS SELECT * FROM posts
WHERE editorial_review IS NULL OR editorial_review->>'path' <> '';
