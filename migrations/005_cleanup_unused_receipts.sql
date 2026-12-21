-- The metered search demo no longer writes receipt rows. Remove its empty
-- table, but preserve any historical rows under an explicit legacy name.
DO $$
BEGIN
    IF to_regclass('public.metered_receipts') IS NOT NULL THEN
        IF EXISTS (SELECT 1 FROM public.metered_receipts LIMIT 1) THEN
            IF to_regclass('public.metered_receipts_legacy') IS NOT NULL THEN
                RAISE EXCEPTION 'metered_receipts has data and metered_receipts_legacy already exists';
            END IF;
            ALTER TABLE public.metered_receipts RENAME TO metered_receipts_legacy;
        ELSE
            DROP TABLE public.metered_receipts;
        END IF;
    END IF;
END $$;
