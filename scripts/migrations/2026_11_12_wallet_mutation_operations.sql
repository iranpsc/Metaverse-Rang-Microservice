-- Durable idempotency ledger for wallet balance mutations.
-- migrate:up
CREATE TABLE wallet_mutation_operations (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  idempotency_key VARCHAR(128) NOT NULL,
  user_id BIGINT UNSIGNED NOT NULL,
  asset VARCHAR(16) NOT NULL,
  direction ENUM('credit','debit') NOT NULL,
  amount DECIMAL(20,10) NOT NULL,
  created_at TIMESTAMP NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (id),
  UNIQUE KEY wallet_mutation_operations_key_unique (idempotency_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- migrate:down
DROP TABLE IF EXISTS wallet_mutation_operations;
