-- The three models of a campaign: a letter, an event, the news of the month.
ALTER TABLE email_campaigns
    ADD COLUMN template TEXT NOT NULL DEFAULT 'letter'
        CHECK (template IN ('letter', 'event', 'news')),
    -- the event of an 'event' campaign
    ADD COLUMN event_id BIGINT REFERENCES events(id) ON DELETE SET NULL,
    -- what a 'news' campaign shows, in this order
    ADD COLUMN teaching_ids BIGINT[] NOT NULL DEFAULT '{}',
    ADD COLUMN event_ids BIGINT[] NOT NULL DEFAULT '{}';
