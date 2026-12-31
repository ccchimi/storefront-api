package wholesale

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ccchimi/storefront-api/internal/auth"
)

// DemoPassword is shared by every demo user.
const DemoPassword = "demo-mayorista"

// ErrNotEmpty means the database already has data.
var ErrNotEmpty = errors.New("the database already has data; nothing was seeded")

const demo = `
INSERT INTO price_lists VALUES ('general', 'General', 0), ('autoservicios', 'Autoservicios', 500), ('cadenas', 'Cadenas', 1200);
INSERT INTO accounts (name, tax_id, price_list, credit_limit, payment_days) VALUES
	('Autoservicio El Ceibo', '30500010912', 'autoservicios', 150000000, 30),
	('Kiosco Doña Rosa',      '27123456780', 'general',        20000000,  7),
	('Supermercados Litoral', '30707070702', 'cadenas',       900000000, 45);
INSERT INTO products VALUES
	('YER-1000', 'Yerba mate con palo 1 kg',      'Almacén',   380000, 10, 400, 0),
	('YER-0500', 'Yerba mate con palo 500 g',     'Almacén',   205000, 20, 250, 0),
	('FID-0500', 'Fideos tirabuzón 500 g',        'Almacén',    98000, 24, 600, 0),
	('ARR-1000', 'Arroz largo fino 1 kg',         'Almacén',   145000, 10, 500, 0),
	('ACE-0900', 'Aceite de girasol 900 ml',      'Almacén',   210000, 15, 320, 0),
	('TOM-0520', 'Puré de tomate 520 g',          'Almacén',    76000, 12, 450, 0),
	('GAS-2250', 'Gaseosa cola 2,25 l',           'Bebidas',   260000,  8, 300, 0),
	('AGU-1500', 'Agua mineral 1,5 l',            'Bebidas',    89000,  6, 700, 0),
	('DET-0750', 'Detergente limón 750 ml',       'Limpieza',  132000, 12, 180, 0),
	('LAV-1000', 'Lavandina 1 l',                 'Limpieza',   84000, 12, 220, 0),
	('GAL-0300', 'Galletitas de agua pack x3',    'Galletitas', 118000, 18, 260, 0),
	('ALF-0050', 'Alfajor de dulce de leche 50 g','Golosinas',  42000, 40,  90, 0);
INSERT INTO price_breaks VALUES
	('YER-1000', 10, 300), ('YER-1000', 40, 700), ('FID-0500', 20, 400), ('FID-0500', 60, 900),
	('ACE-0900', 15, 350), ('GAS-2250', 25, 500), ('AGU-1500', 50, 600);
INSERT INTO negotiated_prices VALUES ('cadenas', 'YER-1000', 325000), ('cadenas', 'ACE-0900', 178000), ('autoservicios', 'GAS-2250', 239000);
`

// Seed fills an empty database with a demo distributor.
func (s *Service) Seed(ctx context.Context) error {
	hash, err := auth.Hasher{Iterations: s.cfg.HashIterations}.Hash(DemoPassword)
	if err != nil {
		return err
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM price_lists) OR EXISTS (SELECT FROM users)`).Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrNotEmpty
		}
		if _, err := tx.Exec(ctx, demo); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO users (email, name, role, account_id, password_hash)
			SELECT email, name, role, (SELECT id FROM accounts WHERE tax_id = u.tax_id), $1 FROM (VALUES
				('compras@elceibo.test',     'Marta Ledesma', 'buyer',     '30500010912'),
				('rosa@donarosa.test',       'Rosa Benítez',  'buyer',     '27123456780'),
				('compras@litoral.test',     'Iván Kohan',    'buyer',     '30707070702'),
				('ventas@distribuidora.test',   'Nadia Funes',  'sales',     NULL),
				('deposito@distribuidora.test', 'Omar Quiroga', 'warehouse', NULL),
				('admin@distribuidora.test',    'Elsa Prieto',  'admin',     NULL)
			) AS u (email, name, role, tax_id)`, hash)
		return err
	})
}
