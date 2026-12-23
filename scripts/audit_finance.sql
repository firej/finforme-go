-- Read-only checks across all books. Run on a backup or in a read-only session.
-- The web report scopes the checks to one user and uses arbitrary precision.
SELECT COUNT(*) AS transactions_with_fewer_than_two_splits FROM (
 SELECT t.id FROM transactions t LEFT JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id
 GROUP BY t.id HAVING COUNT(s.id)<2
) anomalies;

SELECT COUNT(*) AS broken_split_references FROM splits s
LEFT JOIN transactions t ON t.id=s.tx_id AND t.user_id=s.user_id
LEFT JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id AND a.account_type<>'ROOT'
WHERE t.id IS NULL OR a.id IS NULL;

SELECT COUNT(*) AS invalid_split_denominators FROM splits
WHERE value_denom IS NULL OR value_denom NOT IN (1,10,100,1000,10000,100000,1000000,10000000,100000000);

-- Scale each valid amount to 10^-8 before summing. The multiplier is integral.
-- Exclude incomplete transactions and FX instead of summing a subset of splits.
SELECT COUNT(*) AS unbalanced_single_currency_transactions FROM (
 SELECT t.id FROM transactions t JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id
 LEFT JOIN accounts a ON a.id=s.account_id AND a.user_id=s.user_id AND a.account_type<>'ROOT'
 LEFT JOIN commodities c ON c.id=a.commodity_id
 GROUP BY t.id HAVING COUNT(*)>=2
 AND COUNT(NULLIF(TRIM(c.mnemonic),''))=COUNT(*)
 AND COUNT(DISTINCT UPPER(TRIM(c.mnemonic)))=1
 AND COUNT(CASE WHEN s.value_denom IN (1,10,100,1000,10000,100000,1000000,10000000,100000000) THEN 1 END)=COUNT(*)
 AND SUM(CAST(s.value_num AS DECIMAL(38,0)) * CAST(100000000 / NULLIF(s.value_denom,0) AS DECIMAL(10,0)))<>0
) anomalies;

SELECT COUNT(*) AS accounts_without_currency FROM accounts a
LEFT JOIN commodities c ON c.id=a.commodity_id
WHERE a.account_type<>'ROOT' AND NULLIF(TRIM(c.mnemonic),'') IS NULL;

SELECT COUNT(*) AS accounts_with_invalid_currency_precision FROM accounts a
JOIN commodities c ON c.id=a.commodity_id
WHERE a.account_type<>'ROOT' AND (c.fraction IS NULL OR c.fraction NOT IN (1,10,100,1000,10000,100000,1000000,10000000,100000000));

SELECT COUNT(*) AS transactions_missing_direction FROM (
 SELECT t.id FROM transactions t JOIN splits s ON s.tx_id=t.id AND s.user_id=t.user_id
 GROUP BY t.id HAVING COUNT(*)>=2 AND (MIN(s.value_num)>=0 OR MAX(s.value_num)<=0)
) anomalies;
