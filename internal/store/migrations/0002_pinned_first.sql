CREATE INDEX items_user_pinned_id ON items(user_id, pinned, id);
DROP INDEX items_user_id;
