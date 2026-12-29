-- Backfill `user.discord_id` for existing pure-Discord owner rows created while Better Auth
-- stripped `input: false` additionalFields from `mapProfileToUser`.
-- Strictly excludes any user with a non-Discord Studio provider row (`twitch`, `google`, etc.)
-- and validates that `account.account_id` is a 17-22 digit Discord snowflake.
UPDATE `user`
SET `discord_id` = (
	SELECT `a`.`account_id`
	FROM `account` `a`
	WHERE `a`.`user_id` = `user`.`id`
		AND `a`.`provider_id` = 'discord'
		AND length(`a`.`account_id`) BETWEEN 17 AND 22
		AND `a`.`account_id` NOT GLOB '*[^0-9]*'
	ORDER BY `a`.`created_at` ASC
	LIMIT 1
)
WHERE (`discord_id` IS NULL OR trim(`discord_id`) = '')
	AND EXISTS (
		SELECT 1
		FROM `account` `a`
		WHERE `a`.`user_id` = `user`.`id`
			AND `a`.`provider_id` = 'discord'
			AND length(`a`.`account_id`) BETWEEN 17 AND 22
			AND `a`.`account_id` NOT GLOB '*[^0-9]*'
	)
	AND NOT EXISTS (
		SELECT 1
		FROM `account` `a`
		WHERE `a`.`user_id` = `user`.`id`
			AND `a`.`provider_id` != 'discord'
	);
