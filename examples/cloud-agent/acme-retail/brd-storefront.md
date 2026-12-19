# Business Requirements Document: Acme Retail Online Storefront

Project name: Acme Retail Online Storefront

This is a fictional document for Oprelease.ai tutorials. Acme Retail is not a real company.

## 1. Background

Acme Retail sells home goods in 140 stores across the UK and Ireland. The current e-commerce website runs on two ageing servers in a colocation facility and went down twice during last year's Black Friday sale.

## 2. Goals

Move the storefront to the cloud before the next peak season, keep customer data in the UK, and cut hosting cost.

## 3. Users and load

- The site serves about 1.2 million monthly users.
- On Black Friday we expect up to 400 requests per second at peak.
- Store staff use the same back office from 140 stores.

## 4. Functional requirements

- FR-1 The system must allow customers to browse products, search and filter.
- FR-2 The system must allow customers to pay by card through our payment provider.
- FR-3 The system must let staff update stock levels and prices.

## 5. Non-functional requirements

- NFR-1 Availability of 99.9% per month, measured at the load balancer.
- NFR-2 Recovery: RTO of 4 hours and RPO of 15 minutes.
- NFR-3 All customer data must be stored and processed in the UK.
- NFR-4 Card payments must meet PCI DSS. Personal data is subject to UK GDPR.
- NFR-5 Product images and catalogue data total about 800 GB.

## 6. Technology

- The current application is written in Node.js with a PostgreSQL database.
- The team has containers experience but no Kubernetes skills.
- Acme already uses AWS for its data warehouse.

## 7. Budget and timeline

- Hosting budget is £4,000 per month.
- Go-live by Oct 2027, ahead of the peak season.
